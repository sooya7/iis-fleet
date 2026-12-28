"""Single-user Linux job runner. All operations are selected from a closed list."""
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import signal
import subprocess as sp
import sys
import tempfile
import threading
import time

ROOT = Path.home() / '.local/state/iis-fleet'
AGENTS = ('agy', 'claude', 'codex', 'opencode')
END = ('success', 'failed', 'cancelled', 'timeout', 'blocked')
SAFE = r'[a-zA-Z0-9][a-zA-Z0-9_.-]{0,48}'
MAX = 32768


def write(path, obj):
    with tempfile.NamedTemporaryFile(mode='w', dir=path.parent, delete=False) as f:
        json.dump(obj, f, ensure_ascii=False)
        f.flush()
        os.fsync(f.fileno())
    os.replace(f.name, path)


def read(path):
    return json.loads(path.read_text())


def scrub(text):
    text = re.sub(r'(?i)(bearer\s+|(?:api[_-]?key|token|password|secret)\s*[:=]\s*)\S+', '[hidden]', text)
    text = re.sub(r'\b(?:sk-|ghp_|github_pat_)[\w.-]{10,}', '[hidden]', text)
    return re.sub(r'[\x00-\x08\x0b-\x1f\x7f\u202a-\u202e\u2066-\u2069]', '', text)


def is_adapter(a):
    return isinstance(a,str) and re.fullmatch(r'local\.[a-z][a-z0-9_-]{0,31}',a) is not None


def adapters():
    return {f'local.{p.stem}':p for p in (ROOT/'adapters').glob('*.py')
            if p.is_file() and not p.is_symlink() and is_adapter('local.'+p.stem)}


def validate(j):
    if set(j) - {'node','agent','action','project','prompt','timeout','model','mode','after','include'}:
        raise ValueError('unknown field')
    for key in ('node','project'):
        if not re.fullmatch(SAFE, j.get(key, 'desk' if key == 'project' else '')):
            raise ValueError(key)
    mode = j.get('action', 'ask')
    if mode not in ('health', 'version', 'ask'):
        raise ValueError('action')
    if mode != 'health' and j.get('agent') not in AGENTS and not is_adapter(j.get('agent')):
        raise ValueError('agent')
    if is_adapter(j.get('agent')) and (mode!='ask' or j.get('mode','plan')!='plan' or 'model' in j):
        raise ValueError('custom adapter only supports plan with local configuration')
    if mode == 'health' and 'agent' in j:
        raise ValueError('health does not take agent')
    if type(j.get('timeout', 900)) is not int or not 1 <= j.get('timeout',900) <= 14400:
        raise ValueError('timeout')
    if j.get('mode','plan') not in ('plan','edit') or ('mode' in j and mode!='ask'):
        raise ValueError('invalid agent mode')
    if mode == 'ask':
        p = j.get('prompt')
        if not isinstance(p,str) or not p.strip() or len(p)>MAX or '\0' in p:
            raise ValueError('prompt')
        if p.lstrip().startswith('/'):
            raise ValueError('slash commands disabled')
        if 'model' in j and not re.fullmatch(r'[a-zA-Z0-9][a-zA-Z0-9_./:#-]{0,120}',j['model']):
            raise ValueError('model')
    elif 'model' in j or 'prompt' in j or j.get('include'):
        raise ValueError('only ask takes input')


def binaries():
    return {a: shutil.which(a) for a in AGENTS}


def project_edit(registered):
    names = [k for k in registered if isinstance(k, str) and re.fullmatch(SAFE, k)]
    allow = ROOT/'editable.json'
    if not allow.exists():
        return {k: False for k in names}
    if allow.is_symlink() or not allow.is_file():
        return {}
    try:
        raw = read(allow)
    except (OSError, ValueError):
        return {}
    if not isinstance(raw, list):
        return {}
    allowed = {x for x in raw if isinstance(x, str)}
    return {k: (k != 'desk' and k in allowed) for k in names}


def inventory():
    found = binaries()
    processes = {a:0 for a in AGENTS}
    for entry in Path('/proc').glob('[0-9]*/comm'):
        try:
            if entry.stat().st_uid == os.getuid():
                name = entry.read_text().strip()
                if name in processes:
                    processes[name] += 1
        except OSError:
            pass
    registered = [k for k in projects() if isinstance(k, str) and re.fullmatch(SAFE, k)]
    return dict(agents=[k for k,v in found.items() if v], adapters=sorted(adapters()), processes=processes,
                projects=registered, editable=project_edit(registered),
                freeMiB=shutil.disk_usage(ROOT).free//1048576,
                load1=round(os.getloadavg()[0],2))


def projects():
    p = ROOT/'projects.json'
    return dict({'desk':str(ROOT/'desk')}, **(read(p) if p.exists() else {}))


def workspace(job):
    name = job.get('project','desk')
    if name == 'desk':
        (ROOT/'desk').mkdir(exist_ok=True)
    path = Path(projects()[name])
    if not path.is_absolute() or not path.is_dir():
        raise ValueError('project unavailable')
    if job.get('mode')=='edit':
        allow = ROOT/'editable.json'
        if name=='desk' or not allow.is_file() or name not in read(allow):
            raise ValueError('edits not enabled')
    return path.resolve()


def command(j, folder):
    a = j['agent']
    if is_adapter(a):
        script = adapters().get(a)
        if not script:
            raise ValueError('adapter unavailable')
        payload = {'id':folder.name,'prompt':j['prompt'],'project':j.get('project','desk')}
        return [sys.executable,'-I',str(script)],json.dumps(payload).encode()
    binary = binaries()[a]
    if not binary:
        raise ValueError('CLI missing')
    if j.get('action') == 'version':
        return [binary,'--version'], b''
    args = {
        'agy':['--mode','plan','--sandbox','--disable-slash-commands',
               '--input-format','stream-json','--output-format','stream-json'],
        'claude':['-p','--permission-mode','plan','--no-session-persistence',
                  '--tools','Read,Grep,Glob','--output-format','json'],
        'codex':['exec','--sandbox','read-only','--skip-git-repo-check',
                 '--output-last-message',str(folder/'answer')],
        'opencode':['run','--agent','plan','--format','json']
    }[a]
    if j.get('mode')=='edit':
        if a=='agy':
            args[1]='accept-edits'
        elif a=='claude':
            args=['-p','--permission-mode','acceptEdits','--no-session-persistence','--output-format','json']
        elif a=='codex':
            args[2]='workspace-write'
        elif a=='opencode':
            args[2]='build'
    if j.get('model'):
        args += ['--model',j['model']]
    if a == 'codex':
        args.append('-')
    p = j['prompt']
    if a == 'agy':
        p = json.dumps(dict(event='user', message={'content':p}))+'\n'
    return [binary]+args, p.encode()


def answer(j, folder, out):
    if j.get('action') == 'version':
        return out.strip()[:200]
    if is_adapter(j['agent']):
        return json.loads(out)['result']
    if j['agent'] == 'codex':
        with open(folder/'answer','rb') as f:
            return f.read(MAX*4).decode(errors='replace')
    if j['agent'] == 'claude':
        result = json.loads(out)
        if not result.get('is_error'):
            return result['result']
    if j['agent'] == 'agy':
        for line in reversed(out.splitlines()):
            if line.startswith('{'):
                e = json.loads(line)
                if e.get('event') == 'result':
                    result = e['result']
                    if result.get('is_error') or result.get('error'):
                        break
                    return result['response']
    if j['agent'] == 'opencode':
        chunks = []
        for line in out.splitlines():
            if line.startswith('{'):
                e = json.loads(line)
                if e.get('type')=='error':
                    raise ValueError('agent error')
                if e.get('type')=='text':
                    chunks.append(e['part']['text'])
        return '\n'.join(chunks)
    raise ValueError('no final answer')


def execute(j, folder, cwd):
    if (folder/'cancel').exists():
        return 'cancelled',''
    if j.get('action') == 'health':
        return 'success',json.dumps(inventory())
    args, payload = command(j,folder)
    # Avoid blocking on a full stdin or retaining unbounded agent transcripts.
    tail = bytearray()
    with tempfile.TemporaryFile() as inp:
        inp.write(payload)
        inp.seek(0)
        proc = sp.Popen(args, stdin=inp, stdout=sp.PIPE, stderr=sp.DEVNULL,
                        cwd=cwd, start_new_session=True)
    def drain():
        while True:
            part = proc.stdout.read1(65536)
            if not part:
                return
            tail.extend(part)
            del tail[:-2097152]
    thread = threading.Thread(target=drain,daemon=True)
    thread.start()
    end = time.monotonic()+j.get('timeout',900)
    while proc.poll() is None:
        cancelled = (folder/'cancel').exists()
        if cancelled or time.monotonic() >= end:
            for sig in [signal.SIGTERM,signal.SIGKILL]:
                try:
                    os.killpg(proc.pid,sig)
                except ProcessLookupError:
                    break
                if sig == signal.SIGTERM:
                    time.sleep(0.4)
            proc.wait()
            return ('cancelled' if cancelled else 'timeout'),''
        time.sleep(.15)
    thread.join(2)
    if proc.returncode:
        return 'failed','CLI exit '+str(proc.returncode)
    result = answer(j,folder,tail.decode(errors='replace'))
    if not isinstance(result,str) or not result.strip():
        return 'failed','empty result'
    return 'success',scrub(result)[:MAX]


def lock(path):
    f = path.open('a')
    try:
        fcntl.flock(f,fcntl.LOCK_EX|fcntl.LOCK_NB)
    except BlockingIOError:
        f.close()
        return None
    return f


def snapshot(folder):
    if (folder/'result').exists():
        return read(folder/'result')
    if not folder.exists():
        return {'state':'missing'}
    guard = lock(folder/'alive')
    if guard is None:
        return {'state':'running'}
    guard.close()
    if (folder/'result').exists():
        return read(folder/'result')
    if time.time()-folder.stat().st_mtime<2:
        return {'state':'running'}
    return {'state':'uncertain','output':'runner stopped without receipt'}


def handle(req):
    op = req['op']
    if op=='inventory':
        return inventory()
    key = req['id']
    if not re.fullmatch('[a-f0-9]{32}',key):
        raise ValueError('id')
    folder = ROOT/key
    if op in ('cancel','get'):
        if op=='cancel' and folder.exists():
            (folder/'cancel').touch()
        return snapshot(folder)
    if op!='start':
        raise ValueError('op')
    j = req['job']
    validate(j)
    cwd = workspace(j)
    try:
        folder.mkdir()
    except FileExistsError:
        return snapshot(folder)
    # A simultaneous status reader can hold this lock for a few microseconds.
    with (folder/'alive').open('a') as guard:
        fcntl.flock(guard,fcntl.LOCK_EX)
        mutex = lock(ROOT/('work-'+hashlib.sha256(os.fsencode(cwd)).hexdigest()))
        if mutex is None:
            write(folder/'result',dict(state='blocked',output='workspace busy'))
            return snapshot(folder)
        with mutex:
            req['cwd'] = str(cwd)
            with tempfile.TemporaryFile() as data:
                data.write(json.dumps(req).encode())
                data.seek(0)
                sp.Popen([sys.executable,'-I',str(Path(__file__).resolve()),'worker'],
                         stdin=data, stdout=sp.DEVNULL,stderr=sp.DEVNULL,
                         start_new_session=True,pass_fds=(guard.fileno(),mutex.fileno()))
    return {'state':'running'}


def worker(req):
    folder = ROOT/req['id']
    try:
        state,output = execute(req['job'],folder,req['cwd'])
    except Exception as e:
        state,output = 'failed',type(e).__name__+' (check CLI, login, project or output format)'
    finally:
        (folder/'answer').unlink(missing_ok=True)
    write(folder/'result',dict(state=state,output=output,finished=int(time.time())))


if __name__=='__main__':
    os.umask(0o077)
    if os.getuid()==0:
        sys.exit('runner requires a non-root account')
    os.environ['PATH'] = f"/opt/agents:{Path.home()}/.local/bin:{Path.home()}/.opencode/bin:/usr/local/bin:/usr/bin:/bin"
    ROOT.mkdir(mode=0o700,parents=True,exist_ok=True)
    request = json.load(sys.stdin)
    if sys.argv[1:]==['worker']:
        worker(request)
    else:
        try:
            print(json.dumps(handle(request)))
        except Exception as e:
            print(json.dumps(dict(state='failed',output='runner rejected: '+type(e).__name__)))
