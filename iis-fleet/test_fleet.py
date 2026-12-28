"""Offline end-to-end tests. Use unprivileged Linux user."""
import json, os, shutil, subprocess, sys, tempfile, time, unittest, uuid
from pathlib import Path
from unittest.mock import patch
import node, fleet

MOCK = """#!/usr/bin/env python3
import json, pathlib, sys, time
agent=pathlib.Path(sys.argv[0]).name
p=sys.stdin.read()
if agent=='agy':
    p=json.loads(p)['message']['content']
with open(pathlib.Path.home()/'calls','a') as f:
    print(json.dumps([agent,p]),file=f)
if p=='slow':
    time.sleep(10)
if p=='fail':
    sys.exit(5)
result=agent+' '+p
if agent=='agy':
    print(json.dumps(dict(event='result',result=dict(response=result))))
elif agent=='claude':
    print(json.dumps(dict(result=result)))
elif agent=='codex':
    pathlib.Path(sys.argv[sys.argv.index('--output-last-message')+1]).write_text(result)
else:
    print(json.dumps(dict(type='text',part=dict(text=result))))
"""
SSH="""#!/usr/bin/env python3
import os,shlex,sys
from pathlib import Path
dest=Path(__file__).parent/sys.argv[-2]
assert dest.name in ('alpha','beta')
os.environ['HOME']=str(dest)
os.chdir(dest)
cmd=shlex.split(sys.argv[-1])
os.execvp(cmd[0],cmd)
"""

def task(agent='agy',prompt='test',host='beta',**kwargs):
    return dict(node=host,agent=agent,prompt=prompt,**kwargs)


class Tests(unittest.TestCase):
    def setUp(self):
        tmp=tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.base=Path(tmp.name)
        for name in ('node.py','fleet.py','audit.py'):
            shutil.copyfile(Path(__file__).parent/name,self.base/name)
        node.write(self.base/'fleet.json',{k:{'host':k} for k in ['alpha','beta']})
        runner=self.base/'node.py'
        runner.write_text(runner.read_text().replace('/opt/agents:', ''))
        ssh=self.base/'ssh'
        ssh.write_text(SSH)
        ssh.chmod(0o700)
        for n in ('alpha','beta'):
            b=self.base/n/'.local/bin'
            b.mkdir(parents=True)
            for a in node.AGENTS:
                (b/a).write_text(MOCK)
                (b/a).chmod(0o700)
        env=patch.dict(os.environ,PATH=str(self.base)+':'+os.environ['PATH'])
        env.start()
        self.addCleanup(env.stop)
        self.cli('install','alpha','beta')

    def cli(self,*args,plan=None,rc=0):
        p=subprocess.run([sys.executable,str(self.base/'fleet.py'),*args],
                 input=json.dumps(plan),text=True,capture_output=True,timeout=24)
        self.assertEqual(p.returncode,rc,p.stdout+p.stderr)
        return json.loads(p.stdout or p.stderr)

    def wait_for(self,predicate):
        for _ in range(120):
            if predicate():
                return
            time.sleep(.1)
        self.fail('deadline')

    def test_adapter(self):
        self.cli('install-audit','beta')
        plan={'source':dict(node='alpha',action='health'),
              'check':task('local.audit','check',include=['source'])}
        result=self.cli('run','-',plan=plan)
        rows=json.loads(result['steps']['check']['output'])
        self.assertEqual(rows[0]['source'],'source')
        self.assertEqual(rows[0]['cliCount'],4)
        self.cli('check','-',plan={'a':task('local.../etc')},rc=2)

    def test_handoff(self):
        plan={'a':task(prompt='中文 $()'), 'b':task('claude','review','alpha',include=['a']),
              'c':task('codex','third',after=['b']), 'd':task('opencode','check','alpha',include=['c'])}
        r=self.cli('run','-','--key','task-1',plan=plan)
        self.assertIn('中文',r['steps']['b']['output'])
        self.assertEqual(r['steps']['c']['output'],'codex third')
        self.assertIn('codex third',r['steps']['d']['output'])
        dup=self.cli('submit','-','--key','task-1',plan=plan)
        self.assertTrue(dup['duplicate'])
        self.assertEqual(dup['run'],r['run'])
        plan['a']['prompt']='changed'
        self.cli('submit','-','--key','task-1',plan=plan,rc=2)
        self.assertEqual(len((self.base/'beta/calls').read_text().splitlines()),2)

    def test_failure_and_timeout(self):
        plan={'a':task('claude','fail'),'b':task('agy','slow','alpha',timeout=1),
              'c':task('codex','third',after=['a'])}
        result=self.cli('run','-',plan=plan,rc=1)['steps']
        self.assertEqual([v['state'] for v in result.values()],['failed','timeout','blocked'])

    def test_cancel_and_conflict(self):
        plan={'a':task(prompt='slow')}
        key=self.cli('submit','-',plan=plan)['run']
        self.wait_for(lambda:(self.base/'beta/calls').exists())
        other=self.cli('run','-',plan=plan,rc=1)['steps']['a']
        self.assertEqual(other['state'],'blocked')
        self.cli('cancel',key)
        self.wait_for(lambda:node.read(self.base/'runs'/key/'state')['a']['state']=='cancelled')

    def test_duplicate_remote(self):
        script=next((self.base/'beta'/fleet.SCRIPT).parent.glob('node-*.py'))
        request={'op':'start','id':uuid.uuid4().hex,'job':task('claude')}
        for _ in range(2):
            subprocess.run([sys.executable,str(script)],input=json.dumps(request).encode(),
                env=dict(os.environ,HOME=str(self.base/'beta')),capture_output=True,check=True)
        self.wait_for(lambda:(script.parent/request['id']/'result').exists())
        self.assertEqual(len((self.base/'beta/calls').read_text().splitlines()),1)

    def test_validation(self):
        for j in [dict(agent='unknown'),dict(project='../'),dict(after=['a']),dict(command='id'),
                  dict(model='--flag'),dict(timeout=0),dict(mode='auto'),dict(prompt='/help')]:
            base=task()
            base.update(j)
            self.cli('check','-',plan={'a':base},rc=2)
        self.assertEqual(node.scrub('password=something'),'[hidden]')
        r=self.cli('run','-',plan={'a':task(mode='edit')},rc=1)
        self.assertEqual(r['steps']['a']['state'],'failed')

    def test_lost_reply(self):
        with patch.object(fleet,'RUNS',self.base/'runs'),patch.object(fleet,'CONFIG',self.base/'fleet.json'):
            job=fleet.create({'a':task()})
            ops=[]
            def disconnected(host,req):
                ops.append(req['op'])
                raise OSError('unavailable')
            with patch.object(fleet,'transport',disconnected),patch.object(time,'sleep'):
                self.assertFalse(fleet.monitor(job))
            self.assertEqual(ops,['start','get','get'])
            self.assertEqual(fleet.report(job)['steps']['a']['state'],'uncertain')
            with patch.object(fleet,'transport',return_value=dict(state='success',output='recovered')) as transport:
                self.assertTrue(fleet.monitor(job))
                self.assertEqual(transport.call_args.args[1]['op'],'get')

    def test_project_edit_capabilities(self):
        state_dir=self.base/'alpha'/'.local/state/iis-fleet'
        work_ok=self.base/'alpha'/'work-ok'
        work_ro=self.base/'alpha'/'work-ro'
        work_ok.mkdir()
        work_ro.mkdir()
        node.write(state_dir/'projects.json',{
            'app':str(work_ok),
            'docs':str(work_ro),
            '/srv/misconfigured/path':str(work_ok),
            '../bad-alias':str(work_ro),
            'bad name':str(work_ro),
        })

        # Missing editable.json -> all vetted registered projects explicitly read-only, no paths/malformed names
        inv=self.cli('nodes','alpha')['alpha']
        self.assertEqual(inv['projects'],['desk','app','docs'])
        self.assertEqual(inv['editable'],{'desk':False,'app':False,'docs':False})
        serialized=json.dumps(inv)
        self.assertNotIn(str(work_ok),serialized)
        self.assertNotIn('/srv/misconfigured/path',serialized)
        self.assertNotIn('../bad-alias',serialized)
        self.assertNotIn('bad name',serialized)

        # Allowlist with registered, desk, unregistered, path, and non-string entries
        node.write(state_dir/'editable.json',['app','desk','unregistered-secret','/etc/passwd','/srv/misconfigured/path',123,None])
        inv=self.cli('nodes','alpha')['alpha']
        self.assertEqual(inv['projects'],['desk','app','docs'])
        self.assertEqual(inv['editable'],{'desk':False,'app':True,'docs':False})
        serialized=json.dumps(inv)
        self.assertNotIn('unregistered-secret',serialized)
        self.assertNotIn('/etc/passwd',serialized)
        self.assertNotIn('/srv/misconfigured/path',serialized)
        self.assertNotIn(str(work_ok),serialized)

        # Server-side enforcement remains unchanged: allowlisted edits succeed, denied/desk rejected
        ok_run=self.cli('run','-',plan={'a':task(host='alpha',project='app',mode='edit')})
        self.assertEqual(ok_run['steps']['a']['state'],'success')
        denied_run=self.cli('run','-',plan={'a':task(host='alpha',project='docs',mode='edit')},rc=1)
        self.assertEqual(denied_run['steps']['a']['state'],'failed')
        desk_run=self.cli('run','-',plan={'a':task(host='alpha',project='desk',mode='edit')},rc=1)
        self.assertEqual(desk_run['steps']['a']['state'],'failed')

        # Malformed editable.json (invalid JSON or wrong JSON type) -> fails closed without breaking inventory/planning
        (state_dir/'editable.json').write_text('{bad json')
        inv=self.cli('nodes','alpha')['alpha']
        self.assertEqual(inv['projects'],['desk','app','docs'])
        self.assertEqual(inv['editable'],{})
        node.write(state_dir/'editable.json',{'app':True})
        inv=self.cli('nodes','alpha')['alpha']
        self.assertEqual(inv['editable'],{})
        plan_run=self.cli('run','-',plan={'a':task(host='alpha',project='app',mode='plan')})
        self.assertEqual(plan_run['steps']['a']['state'],'success')
