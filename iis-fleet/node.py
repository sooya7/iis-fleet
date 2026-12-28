"""Single-user Linux job runner. All operations are selected from a closed list."""
import errno
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import signal
import stat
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
MAX_CONFIG_BYTES = 1048576


class PolicyError(ValueError):
    """Safe, path-free rejection error for project and permission policy checks."""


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


def _is_same_or_within(path, base):
    return path == base or path.is_relative_to(base)


def check_state_dir():
    try:
        st = os.lstat(ROOT)
    except OSError:
        raise PolicyError('state directory unavailable')
    if stat.S_ISLNK(st.st_mode) or not stat.S_ISDIR(st.st_mode):
        raise PolicyError('state directory must be a real directory')
    if st.st_uid != os.getuid():
        raise PolicyError('state directory must be owned by current user')
    if st.st_mode & 0o022:
        raise PolicyError('state directory must not be group or world writable')
    return ROOT.resolve(strict=True)


_MISSING = object()


def read_config(path, label):
    flags = os.O_RDONLY | getattr(os, 'O_NOFOLLOW', 0) | getattr(os, 'O_NONBLOCK', 0)
    try:
        fd = os.open(path, flags)
    except FileNotFoundError:
        return _MISSING
    except OSError as exc:
        if exc.errno == errno.ELOOP:
            raise PolicyError(f'{label} must not be a symlink')
        raise PolicyError(f'{label} is unreadable')
    try:
        st = os.fstat(fd)
        if not stat.S_ISREG(st.st_mode):
            raise PolicyError(f'{label} must be a regular file')
        if st.st_uid != os.getuid():
            raise PolicyError(f'{label} must be owned by current user')
        if st.st_mode & 0o022:
            raise PolicyError(f'{label} must not be group or world writable')
        if st.st_size > MAX_CONFIG_BYTES:
            raise PolicyError(f'{label} exceeds maximum size')
        with os.fdopen(fd, 'rb') as f:
            fd = -1
            raw_bytes = f.read(MAX_CONFIG_BYTES + 1)
        if len(raw_bytes) > MAX_CONFIG_BYTES:
            raise PolicyError(f'{label} exceeds maximum size')
        try:
            return json.loads(raw_bytes.decode('utf-8'))
        except (UnicodeDecodeError, json.JSONDecodeError):
            raise PolicyError(f'{label} is invalid JSON')
    finally:
        if fd >= 0:
            os.close(fd)


def load_projects():
    check_state_dir()
    raw = read_config(ROOT/'projects.json', 'projects.json')
    if raw is _MISSING:
        return {}
    if not isinstance(raw, dict):
        raise PolicyError('projects.json must be a JSON object')
    if 'desk' in raw:
        raise PolicyError('projects.json cannot override reserved alias desk')
    return raw


def load_editable():
    check_state_dir()
    raw = read_config(ROOT/'editable.json', 'editable.json')
    if raw is _MISSING:
        return None
    if not isinstance(raw, list):
        raise PolicyError('editable.json must be a JSON array')
    return {x for x in raw if isinstance(x, str) and x != 'desk' and re.fullmatch(SAFE, x)}


def validate_desk_dir():
    root_dir = check_state_dir()
    desk = ROOT/'desk'
    try:
        st = os.lstat(desk)
    except FileNotFoundError:
        try:
            desk.mkdir(mode=0o700, exist_ok=True)
            st = os.lstat(desk)
        except OSError:
            raise PolicyError('desk directory unavailable')
    except OSError:
        raise PolicyError('desk directory unavailable')
    if stat.S_ISLNK(st.st_mode) or not stat.S_ISDIR(st.st_mode):
        raise PolicyError('desk directory must be a real directory')
    if st.st_uid != os.getuid():
        raise PolicyError('desk directory must be owned by current user')
    try:
        resolved = desk.resolve(strict=True)
        resolved_st = os.stat(resolved)
    except OSError:
        raise PolicyError('desk directory unavailable')
    if resolved != root_dir/'desk' or (resolved_st.st_dev, resolved_st.st_ino) != (st.st_dev, st.st_ino):
        raise PolicyError('desk directory outside allowed scope')
    if not os.access(resolved, os.R_OK | os.X_OK):
        raise PolicyError('desk directory unavailable')
    return resolved, resolved_st


def validate_project_path(raw_path, require_write=False):
    root_dir = check_state_dir()
    if not isinstance(raw_path, str) or not raw_path or '\0' in raw_path:
        raise PolicyError('invalid project path')
    path = Path(raw_path)
    if not path.is_absolute():
        raise PolicyError('project path must be absolute')
    if '..' in path.parts:
        raise PolicyError('project path must not contain parent traversal')
    try:
        lst = os.lstat(path)
    except OSError:
        raise PolicyError('project unavailable')
    if stat.S_ISLNK(lst.st_mode):
        raise PolicyError('project path must not be a symlink')
    if not stat.S_ISDIR(lst.st_mode):
        raise PolicyError('project unavailable')
    try:
        resolved = path.resolve(strict=True)
        st = os.stat(resolved)
    except OSError:
        raise PolicyError('project unavailable')
    if not stat.S_ISDIR(st.st_mode):
        raise PolicyError('project unavailable')
    home_dir = Path.home().resolve()
    node_dir = Path(__file__).resolve().parent
    if resolved == Path(resolved.anchor) or resolved == home_dir:
        raise PolicyError('project path outside allowed scope')
    if _is_same_or_within(resolved, root_dir) or _is_same_or_within(root_dir, resolved):
        raise PolicyError('project path outside allowed scope')
    if _is_same_or_within(resolved, node_dir) or _is_same_or_within(node_dir, resolved):
        raise PolicyError('project path outside allowed scope')
    need = os.R_OK | os.X_OK | (os.W_OK if require_write else 0)
    if not os.access(resolved, need):
        raise PolicyError('project directory not writable' if require_write else 'project unavailable')
    return resolved, st


def project_edit(registered, resolved_projects=None):
    names = [k for k in registered if isinstance(k, str) and re.fullmatch(SAFE, k)]
    try:
        allowed = load_editable()
    except PolicyError:
        return {}
    if allowed is None:
        return {k: False for k in names}
    result = {}
    for k in names:
        can_edit = k != 'desk' and k in allowed
        if can_edit and resolved_projects is not None:
            resolved = resolved_projects.get(k)
            can_edit = resolved is not None and os.access(resolved, os.R_OK | os.W_OK | os.X_OK)
        result[k] = can_edit
    return result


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
    raw_projects = load_projects()
    registered = []
    resolved_projects = {}
    try:
        validate_desk_dir()
        registered.append('desk')
    except PolicyError:
        pass
    for k, v in raw_projects.items():
        if not isinstance(k, str) or not re.fullmatch(SAFE, k):
            continue
        try:
            resolved, _ = validate_project_path(v)
        except PolicyError:
            continue
        registered.append(k)
        resolved_projects[k] = resolved
    return dict(agents=[k for k,v in found.items() if v], adapters=sorted(adapters()), processes=processes,
                projects=registered, editable=project_edit(registered, resolved_projects),
                freeMiB=shutil.disk_usage(ROOT).free//1048576,
                load1=round(os.getloadavg()[0],2))


def projects():
    return dict({'desk': str(ROOT/'desk')}, **load_projects())


def workspace_scope(job):
    name = job.get('project', 'desk')
    mode = job.get('mode', 'plan')
    raw_projects = load_projects()
    if name == 'desk':
        if mode == 'edit':
            raise PolicyError('desk cannot be edited')
        resolved, st = validate_desk_dir()
    else:
        if name not in raw_projects:
            raise PolicyError('unknown project')
        resolved, st = validate_project_path(raw_projects[name], require_write=False)
        if mode == 'edit':
            allowed = load_editable()
            if allowed is None or name not in allowed:
                raise PolicyError('edits not enabled')
            if not os.access(resolved, os.R_OK | os.W_OK | os.X_OK):
                raise PolicyError('project directory not writable')
    return {
        'project': name,
        'mode': mode,
        'cwd': str(resolved),
        'dev': st.st_dev,
        'ino': st.st_ino,
    }


def workspace(job):
    return Path(workspace_scope(job)['cwd'])


def verify_worker_scope(job, expected_cwd, expected_scope):
    validate(job)
    mode = job.get('mode', 'plan')
    try:
        current = workspace_scope(job)
    except PolicyError as exc:
        if mode == 'edit' and str(exc) == 'edits not enabled':
            raise PolicyError('edit permission revoked before start')
        raise
    if not isinstance(expected_scope, dict):
        raise PolicyError('missing workspace scope')
    if (expected_scope.get('project') != current['project']
            or expected_scope.get('mode') != current['mode']
            or expected_scope.get('cwd') != current['cwd']
            or expected_cwd != current['cwd']
            or expected_scope.get('dev') != current['dev']
            or expected_scope.get('ino') != current['ino']):
        raise PolicyError('workspace changed before start')
    return current


def open_verified_cwd(cwd, scope):
    flags = (
        os.O_RDONLY
        | getattr(os, 'O_DIRECTORY', 0)
        | getattr(os, 'O_NOFOLLOW', 0)
        | getattr(os, 'O_CLOEXEC', 0)
    )
    try:
        fd = os.open(cwd, flags)
    except OSError:
        raise PolicyError('workspace changed before start')
    try:
        st = os.fstat(fd)
        if not stat.S_ISDIR(st.st_mode) or (st.st_dev, st.st_ino) != (scope['dev'], scope['ino']):
            raise PolicyError('workspace changed before start')
    except Exception:
        os.close(fd)
        raise
    return fd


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


def execute(j, folder, cwd, scope=None):
    if (folder/'cancel').exists():
        return 'cancelled',''
    if j.get('action') == 'health':
        return 'success',json.dumps(inventory())
    args, payload = command(j,folder)
    dir_fd = open_verified_cwd(cwd, scope) if scope is not None else None
    try:
        # Avoid blocking on a full stdin or retaining unbounded agent transcripts.
        tail = bytearray()
        with tempfile.TemporaryFile() as inp:
            inp.write(payload)
            inp.seek(0)
            popen_kwargs = dict(
                stdin=inp,
                stdout=sp.PIPE,
                stderr=sp.DEVNULL,
                start_new_session=True,
            )
            if dir_fd is not None:
                def _enter_verified_dir():
                    os.fchdir(dir_fd)
                    os.close(dir_fd)
                popen_kwargs['pass_fds'] = (dir_fd,)
                popen_kwargs['preexec_fn'] = _enter_verified_dir
            else:
                popen_kwargs['cwd'] = cwd
            proc = sp.Popen(args, **popen_kwargs)
    finally:
        if dir_fd is not None:
            os.close(dir_fd)
    def drain():
        while True:
            part = proc.stdout.read1(65536)
            if not part:
                return
            tail.extend(part)
            del tail[:-2097152]
    thread = threading.Thread(target=drain,daemon=True)
    thread.start()
    try:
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
                thread.join(2)
                return ('cancelled' if cancelled else 'timeout'),''
            time.sleep(.15)
        thread.join(2)
    finally:
        proc.stdout.close()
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
    scope = workspace_scope(j)
    cwd = scope['cwd']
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
            req['cwd'] = cwd
            req['scope'] = scope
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
        scope = verify_worker_scope(req['job'], req.get('cwd'), req.get('scope'))
        state,output = execute(req['job'],folder,scope['cwd'],scope)
    except PolicyError as e:
        state,output = 'failed','runner rejected: '+str(e)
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
    if not ROOT.is_symlink():
        ROOT.mkdir(mode=0o700,parents=True,exist_ok=True)
    request = json.load(sys.stdin)
    if sys.argv[1:]==['worker']:
        worker(request)
    else:
        try:
            print(json.dumps(handle(request)))
        except PolicyError as e:
            print(json.dumps(dict(state='failed',output='runner rejected: '+str(e))))
        except Exception as e:
            print(json.dumps(dict(state='failed',output='runner rejected: '+type(e).__name__)))
