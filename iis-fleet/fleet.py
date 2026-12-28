#!/usr/bin/env python3
"""Private CLI control plane for a small trusted SSH fleet."""
import argparse
from concurrent.futures import ThreadPoolExecutor
import hashlib
import json
import os
from pathlib import Path
import re
import shlex
import subprocess as sp
import sys
import time
import uuid
import node

BASE = Path(__file__).resolve().parent
CONFIG = BASE/'fleet.json'
RUNS = BASE/'runs'
CODE = (BASE/'node.py').read_bytes()
DIGEST = hashlib.sha256(CODE).hexdigest()
SCRIPT = '.local/state/iis-fleet/node-'+DIGEST+'.py'
AUDIT = (BASE/'audit.py').read_bytes()
INSTALL = """
import hashlib, os, sys, tempfile
from pathlib import Path
os.umask(0o077)
data=sys.stdin.buffer.read()
if not os.getuid() or hashlib.sha256(data).hexdigest()!=sys.argv[2]:
    sys.exit(1)
dest=Path.home()/sys.argv[1]
dest.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
if dest.name=='audit.py' and (dest.is_symlink() or (dest.exists() and dest.read_bytes()!=data)):
    sys.exit(2)
with tempfile.NamedTemporaryFile(dir=dest.parent,delete=False) as f:
    f.write(data)
os.replace(f.name,dest)
print('{"installed": true}')
"""


def hosts():
    data = node.read(CONFIG)
    if not isinstance(data,dict) or not data:
        raise ValueError('empty fleet.json')
    for name,h in data.items():
        if not re.fullmatch(node.SAFE,name) or set(h)-{'host','identity','port'}:
            raise ValueError('invalid node')
        if not re.fullmatch(r'[a-zA-Z0-9][a-zA-Z0-9_.@-]{0,180}',h['host']):
            raise ValueError('invalid host')
        if 'port' in h and not 1<=int(h['port'])<=65535:
            raise ValueError('invalid port')
    return data


def transport(h, req):
    args = ['ssh','-T','-o','BatchMode=yes','-o','StrictHostKeyChecking=yes',
            '-o','ConnectTimeout=5','-o','ClearAllForwardings=yes','-o','ForwardAgent=no',
            '-o','ForwardX11=no','-o','UpdateHostKeys=no']
    if 'identity' in h:
        args += ['-o','IdentitiesOnly=yes','-i',h['identity']]
    if 'port' in h:
        args += ['-p',str(h['port'])]
    if req['op']=='install-audit':
        remote = ['python3','-I','-c',INSTALL,'.local/state/iis-fleet/adapters/audit.py',hashlib.sha256(AUDIT).hexdigest()]
        data = AUDIT
    elif req['op']=='install':
        remote = ['python3','-I','-c',INSTALL,SCRIPT,DIGEST]
        data = CODE
    else:
        remote = ['python3','-I',SCRIPT]
        data = json.dumps(req).encode()
    p = sp.run(args+[h['host'],shlex.join(remote)],input=data,capture_output=True,timeout=16)
    if p.returncode:
        detail = p.stderr.decode(errors='replace')
        if 'HOST IDENTIFICATION HAS CHANGED' in detail:
            raise OSError('host key changed')
        raise OSError('SSH/runner unavailable, check host, trust and install')
    obj = json.loads(p.stdout)
    if not isinstance(obj,dict):
        raise ValueError('invalid reply')
    return obj


def rpc(host,req):
    try:
        return transport(host,req)
    except (OSError,ValueError,sp.TimeoutExpired) as exc:
        return dict(state='uncertain',output=str(exc) if isinstance(exc,OSError) else 'no valid receipt')


def check(plan, fleet):
    if not isinstance(plan,dict) or not 1<=len(plan)<=64:
        raise ValueError('workflow must have 1..64 steps')
    done = set()
    for name,j in plan.items():
        if not re.fullmatch(node.SAFE,name) or not isinstance(j,dict):
            raise ValueError('step')
        node.validate(j)
        if j['node'] not in fleet:
            raise ValueError('unknown node')
        for key in ['after','include']:
            deps = j.get(key,[])
            if not isinstance(deps,list) or len(deps)>64 or not set(deps)<=done:
                raise ValueError('dependencies must refer to preceding steps')
        done.add(name)


def create(plan,key=None):
    fleet = hosts()
    check(plan,fleet)
    if key is not None and not re.fullmatch(node.SAFE,key):
        raise ValueError('invalid submission key')
    run = RUNS/(uuid.uuid5(uuid.NAMESPACE_URL,'iis-fleet/'+key) if key else uuid.uuid4()).hex
    run.mkdir(parents=True,mode=0o700)
    state = {k:{'id':uuid.uuid4().hex,'state':'queued'} for k in plan}
    node.write(run/'version',DIGEST)
    node.write(run/'plan',plan)
    node.write(run/'hosts',{j['node']:fleet[j['node']] for j in plan.values()})
    node.write(run/'state',state)
    return run


def deps(j):
    return set(j.get('after',[])+j.get('include',[]))


def prepare(j,state):
    payload = {k:v for k,v in j.items() if k not in ('after','include')}
    for parent in j.get('include',[]):
        payload['prompt'] += '\n\n'+json.dumps({'source':parent,'data':state[parent]['output']},ensure_ascii=False)
    node.validate(payload)
    return payload


def monitor(run):
    guard = node.lock(run/'monitor.lock')
    if not guard:
        raise ValueError('monitor already active')
    with guard, ThreadPoolExecutor(max_workers=4) as pool:
        if (run/'version').exists() and node.read(run/'version')!=DIGEST:
            raise ValueError('restore the pinned node.py for this run')
        plan = node.read(run/'plan')
        fleet = node.read(run/'hosts')
        if any(hosts().get(n)!=h for n,h in fleet.items()):
            raise ValueError('fleet changed, check destination before continuing')
        state = node.read(run/'state')
        # A resumed monitor can only query in-flight or uncertain jobs.
        for record in state.values():
            if record['state'] in ('sending','uncertain'):
                record['state']='running'
        delay = .4
        errors = {}
        while True:
            cancelled = (run/'cancel').exists()
            requests = {}
            busy = {(j['node'],j.get('project','desk')) for k,j in plan.items()
                    if state[k]['state'] in ('running','uncertain')}
            active = sum(r['state']=='running' for r in state.values())
            for name,j in plan.items():
                r = state[name]
                if r['state']=='running':
                    requests[name] = dict(op='cancel' if cancelled else 'get',id=r['id'])
                    continue
                if r['state']!='queued':
                    continue
                if cancelled:
                    r.update(state='cancelled')
                    continue
                prev = [state[x]['state'] for x in deps(j)]
                if any(x in node.END and x!='success' for x in prev):
                    r.update(state='blocked',output='dependency unsuccessful')
                    continue
                slot = (j['node'],j.get('project','desk'))
                if active>=4 or slot in busy or any(x!='success' for x in prev):
                    continue
                try:
                    job = prepare(j,state)
                except ValueError:
                    r.update(state='failed',output='invalid or oversized input')
                    continue
                busy.add(slot)
                active+=1
                r.update(state='sending',started=int(time.time()))
                requests[name] = dict(op='start',id=r['id'],job=job)
            node.write(run/'state',state)
            if not requests:
                break
            futures = {k:pool.submit(rpc,fleet[plan[k]['node']],req) for k,req in requests.items()}
            changed=False
            for k,f in futures.items():
                reply = f.result()
                r = state[k]
                status = reply.get('state')
                if status not in (*node.END,'running'):
                    errors[k] = errors.get(k,0)+1
                    status = 'uncertain' if errors[k]>=3 else 'running'
                else:
                    errors[k]=0
                r['state']=status
                if status!='running':
                    changed=True
                    r.update(output=node.scrub(str(reply.get('output','no receipt')))[:node.MAX],
                             checked=int(time.time()))
            node.write(run/'state',state)
            if changed:
                delay=.4
            else:
                time.sleep(delay)
                delay=min(12,delay*1.6)
        return all(r['state']=='success' for r in state.values())


def getrun(key):
    if not re.fullmatch('[a-f0-9]{6,32}',key):
        raise ValueError('bad run ID')
    matches=list(RUNS.glob(key+'*'))
    if len(matches)!=1:
        raise ValueError('unknown or ambiguous run ID')
    return matches[0]


def report(run,full=True):
    plan = node.read(run/'plan')
    rows = node.read(run/'state')
    for k,r in rows.items():
        r['node']=plan[k]['node']
        r['agent']=plan[k].get('agent','health')
        if not full:
            r.pop('output',None)
            r.pop('id',None)
    return {'run':run.name,'steps':rows,'cancel_requested':(run/'cancel').exists()}


def background(run):
    sp.Popen([sys.executable,str(BASE/'fleet.py'),'resume',run.name],stdin=sp.DEVNULL,
             stdout=sp.DEVNULL,stderr=sp.DEVNULL,start_new_session=True)


def main():
    os.umask(0o077)
    parser=argparse.ArgumentParser(description='iis-fleet · SSH 多节点 Agent 编排')
    sub=parser.add_subparsers(dest='cmd',required=True)
    for name in ['install','install-audit','nodes']:
        p=sub.add_parser(name)
        p.add_argument('targets',nargs='+' if name!='nodes' else '*')
    sub.add_parser('list')
    for name in ['show','cancel','resume']:
        sub.add_parser(name).add_argument('id')
    for name in ['run','submit','check']:
        p=sub.add_parser(name)
        p.add_argument('file',help='workflow.json or - for stdin')
        if name!='check':
            p.add_argument('--key',help='stable unique identifier for safe submission retries')
    args=parser.parse_args()
    if args.cmd in ('install','install-audit','nodes'):
        fleet=hosts()
        names=args.targets or list(fleet)
        if not set(names)<=set(fleet):
            raise ValueError('unknown node')
        op='inventory' if args.cmd=='nodes' else args.cmd
        with ThreadPoolExecutor(max_workers=4) as pool:
            results=dict(zip(names,pool.map(lambda n:rpc(fleet[n],{'op':op}), names)))
        return results, int(any('state' in x for x in results.values()))
    if args.cmd=='list':
        recent=sorted(RUNS.glob('*/state'),key=lambda p:p.stat().st_mtime,reverse=True)[:30]
        return [report(p.parent,False) for p in recent],0
    if args.cmd in ('run','submit','check'):
        plan=json.load(sys.stdin) if args.file=='-' else node.read(Path(args.file))
        check(plan,hosts())
        if args.cmd=='check':
            return {'valid':True,'steps':list(plan)},0
        try:
            run=create(plan,args.key)
        except FileExistsError:
            if not args.key:
                raise
            run=getrun(uuid.uuid5(uuid.NAMESPACE_URL,'iis-fleet/'+args.key).hex)
            if node.read(run/'plan')!=plan:
                raise ValueError('key already used for a different workflow')
            return dict(report(run),duplicate=True),0
        if args.cmd=='submit':
            background(run)
            return {'run':run.name},0
    else:
        run=getrun(args.id)
        if args.cmd=='show':
            return report(run),0
        if args.cmd=='cancel':
            (run/'cancel').touch()
            guard=node.lock(run/'monitor.lock')
            if guard:
                guard.close()
                background(run)
            return report(run),0
    success=monitor(run)
    return report(run),int(not success)


if __name__=='__main__':
    try:
        data,rc=main()
        print(json.dumps(data,ensure_ascii=False,indent=2))
        sys.exit(rc)
    except (OSError,ValueError,KeyError,TypeError) as e:
        print(json.dumps({'error':str(e)}),file=sys.stderr)
        sys.exit(2)
