"""Offline security and compatibility tests for iis-fleet/node.py."""
import json
import os
from pathlib import Path
import shutil
import stat
import subprocess
import sys
import tempfile
import time
import unittest
from unittest.mock import patch
import uuid

import node


SYNTHETIC_CLAUDE = """#!/usr/bin/env python3
import json, os, pathlib, sys
cwd_st = os.stat('.')
open_fds = {}
for name in os.listdir('/proc/self/fd'):
    try:
        open_fds[int(name)] = os.readlink(f'/proc/self/fd/{name}')
    except OSError:
        pass
log_path = pathlib.Path.home() / 'cli_invocations.jsonl'
record = {
    'argv': sys.argv[1:],
    'cwd': os.getcwd(),
    'cwd_dev': cwd_st.st_dev,
    'cwd_ino': cwd_st.st_ino,
    'open_fds': sorted(open_fds.keys()),
    'fd_targets': {str(k): v for k, v in open_fds.items()},
    'stdin': sys.stdin.read(),
}
with open(log_path, 'a', encoding='utf-8') as f:
    f.write(json.dumps(record) + '\\n')
if '--permission-mode' in sys.argv and 'acceptEdits' in sys.argv:
    (pathlib.Path(os.getcwd()) / '.edited-marker').write_text('edited', encoding='utf-8')
print(json.dumps({'result': 'ok:' + os.getcwd()}))
"""


class NodePermissionTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.base = Path(tmp.name).resolve()
        self.home = self.base / 'home'
        self.home.mkdir(mode=0o700)
        self.state_dir = self.home / '.local/state/iis-fleet'
        self.state_dir.mkdir(parents=True, mode=0o700)

        # Install node.py inside the node state directory (mirrors real deployment).
        self.node_script = self.state_dir / 'node-test.py'
        raw_node = (Path(__file__).parent / 'node.py').read_text(encoding='utf-8')
        self.node_script.write_text(raw_node.replace('/opt/agents:', ''), encoding='utf-8')
        self.node_script.chmod(0o600)

        # Install synthetic CLI in ~/.local/bin/claude.
        bin_dir = self.home / '.local/bin'
        bin_dir.mkdir(parents=True, mode=0o700)
        cli = bin_dir / 'claude'
        cli.write_text(SYNTHETIC_CLAUDE, encoding='utf-8')
        cli.chmod(0o700)

        # Create normal workspace directories.
        self.work_demo = self.home / 'work/demo'
        self.work_demo.mkdir(parents=True, mode=0o700)
        self.work_ro = self.home / 'work/ro'
        self.work_ro.mkdir(parents=True, mode=0o700)
        self.work_external = self.base / 'external-repo'
        self.work_external.mkdir(mode=0o700)
        self.work_sibling = self.home / '.local/state/iis-fleet-sibling'
        self.work_sibling.mkdir(parents=True, mode=0o700)

        self.invocations_log = self.home / 'cli_invocations.jsonl'

    def run_node(self, request, *, worker=False):
        cmd = [sys.executable, '-I', str(self.node_script)]
        if worker:
            cmd.append('worker')
        env = {'HOME': str(self.home), 'PATH': os.environ.get('PATH', '/usr/bin:/bin')}
        proc = subprocess.run(
            cmd,
            input=json.dumps(request).encode('utf-8'),
            env=env,
            capture_output=True,
            timeout=15,
            check=True,
        )
        if worker:
            return proc
        return json.loads(proc.stdout.decode('utf-8'))

    def start_and_wait(self, job):
        job_id = uuid.uuid4().hex
        reply = self.run_node({'op': 'start', 'id': job_id, 'job': job})
        if reply.get('state') != 'running':
            return reply, job_id
        for _ in range(100):
            res = self.run_node({'op': 'get', 'id': job_id})
            if res.get('state') != 'running':
                return res, job_id
            time.sleep(0.05)
        self.fail('timed out waiting for worker result')

    def invocations(self):
        if not self.invocations_log.exists():
            return []
        return [
            json.loads(line)
            for line in self.invocations_log.read_text(encoding='utf-8').splitlines()
            if line.strip()
        ]

    def write_cfg(self, name, obj, mode=0o600, raw=False):
        path = self.state_dir / name
        if path.is_symlink() or path.exists():
            if path.is_dir() and not path.is_symlink():
                shutil.rmtree(path)
            else:
                path.unlink()
        if raw:
            path.write_text(obj, encoding='utf-8')
        else:
            path.write_text(json.dumps(obj), encoding='utf-8')
        path.chmod(mode)
        return path

    def make_job(self, project='desk', mode='plan', prompt='hello'):
        return {
            'node': 'alpha',
            'agent': 'claude',
            'action': 'ask',
            'project': project,
            'mode': mode,
            'prompt': prompt,
            'timeout': 30,
        }

    def test_default_missing_configs_desk_readonly_and_edit_denied(self):
        inv = self.run_node({'op': 'inventory'})
        self.assertEqual(inv['projects'], ['desk'])
        self.assertEqual(inv['editable'], {'desk': False})

        # Built-in desk works in plan mode.
        res, _ = self.start_and_wait(self.make_job(project='desk', mode='plan'))
        self.assertEqual(res['state'], 'success', res)
        calls = self.invocations()
        self.assertEqual(len(calls), 1)
        self.assertEqual(Path(calls[0]['cwd']).resolve(), (self.state_dir / 'desk').resolve())
        self.assertIn('plan', calls[0]['argv'])
        self.assertFalse((self.state_dir / 'desk/.edited-marker').exists())

        # Built-in desk cannot be edited.
        res, _ = self.start_and_wait(self.make_job(project='desk', mode='edit'))
        self.assertEqual(res['state'], 'failed')
        self.assertIn('desk', res['output'])
        self.assertEqual(len(self.invocations()), 1)

        # Unregistered project rejected without falling back to desk or home.
        res, _ = self.start_and_wait(self.make_job(project='demo', mode='plan'))
        self.assertEqual(res['state'], 'failed')
        self.assertIn('unknown project', res['output'])
        self.assertEqual(len(self.invocations()), 1)

    def test_valid_registered_projects_readonly_explicit_edit_and_prefix_sibling(self):
        projects_cfg = self.write_cfg('projects.json', {
            'demo': str(self.work_demo),
            'ro': str(self.work_ro),
            'external': str(self.work_external),
            'sibling': str(self.work_sibling),
        })
        editable_cfg = self.write_cfg('editable.json', ['demo'])
        projects_before = projects_cfg.read_text(encoding='utf-8')
        editable_before = editable_cfg.read_text(encoding='utf-8')

        inv = self.run_node({'op': 'inventory'})
        self.assertEqual(inv['projects'], ['desk', 'demo', 'ro', 'external', 'sibling'])
        self.assertEqual(inv['editable'], {
            'desk': False,
            'demo': True,
            'ro': False,
            'external': False,
            'sibling': False,
        })

        # Read-only on registered project succeeds without writing.
        res, _ = self.start_and_wait(self.make_job(project='demo', mode='plan'))
        self.assertEqual(res['state'], 'success', res)
        self.assertFalse((self.work_demo / '.edited-marker').exists())

        # Explicit edit on allowlisted project succeeds and runs in demo cwd.
        res, _ = self.start_and_wait(self.make_job(project='demo', mode='edit'))
        self.assertEqual(res['state'], 'success', res)
        self.assertTrue((self.work_demo / '.edited-marker').exists())

        # Sibling directory sharing prefix with ROOT is allowed (no prefix string bug).
        res, _ = self.start_and_wait(self.make_job(project='sibling', mode='plan'))
        self.assertEqual(res['state'], 'success', res)

        # External absolute project directory works in plan, rejected in edit.
        res, _ = self.start_and_wait(self.make_job(project='external', mode='plan'))
        self.assertEqual(res['state'], 'success', res)
        count_before = len(self.invocations())
        res, _ = self.start_and_wait(self.make_job(project='external', mode='edit'))
        self.assertEqual(res['state'], 'failed')
        self.assertIn('edits not enabled', res['output'])
        self.assertEqual(len(self.invocations()), count_before)
        self.assertFalse((self.work_external / '.edited-marker').exists())

        # Config files remain untouched.
        self.assertEqual(projects_cfg.read_text(encoding='utf-8'), projects_before)
        self.assertEqual(editable_cfg.read_text(encoding='utf-8'), editable_before)

    def test_projects_json_corruption_wrong_types_reserved_alias_and_permissions(self):
        # 1. Invalid JSON -> distinguishes corrupt config from missing default config.
        cfg = self.write_cfg('projects.json', '{corrupt', raw=True)
        inv = self.run_node({'op': 'inventory'})
        self.assertEqual(inv['state'], 'failed')
        self.assertIn('invalid JSON', inv['output'])
        res, _ = self.start_and_wait(self.make_job(project='desk', mode='plan'))
        self.assertEqual(res['state'], 'failed')
        self.assertIn('invalid JSON', res['output'])
        self.assertEqual(cfg.read_text(encoding='utf-8'), '{corrupt')

        # 2. Wrong JSON types.
        for bad_val in (['demo'], 'demo', 123, None, True):
            self.write_cfg('projects.json', bad_val)
            res, _ = self.start_and_wait(self.make_job(project='desk', mode='plan'))
            self.assertEqual(res['state'], 'failed')
            self.assertIn('JSON object', res['output'])

        # 3. Reserved alias 'desk' cannot be overridden.
        self.write_cfg('projects.json', {'desk': str(self.work_demo), 'demo': str(self.work_demo)})
        inv = self.run_node({'op': 'inventory'})
        self.assertEqual(inv['state'], 'failed')
        self.assertIn('reserved alias desk', inv['output'])
        res, _ = self.start_and_wait(self.make_job(project='desk', mode='plan'))
        self.assertEqual(res['state'], 'failed')
        self.assertIn('reserved alias desk', res['output'])

        # 4. Symlink (valid target & broken target) rejected.
        real_cfg = self.base / 'real-projects.json'
        real_cfg.write_text(json.dumps({'demo': str(self.work_demo)}), encoding='utf-8')
        real_cfg.chmod(0o600)
        cfg_path = self.state_dir / 'projects.json'
        cfg_path.unlink()
        cfg_path.symlink_to(real_cfg)
        res, _ = self.start_and_wait(self.make_job(project='demo', mode='plan'))
        self.assertEqual(res['state'], 'failed')
        self.assertIn('symlink', res['output'])

        cfg_path.unlink()
        cfg_path.symlink_to(self.base / 'does-not-exist.json')
        res, _ = self.start_and_wait(self.make_job(project='desk', mode='plan'))
        self.assertEqual(res['state'], 'failed')
        self.assertIn('symlink', res['output'])

        # 5. Directory instead of regular file rejected.
        cfg_path.unlink()
        cfg_path.mkdir(mode=0o700)
        res, _ = self.start_and_wait(self.make_job(project='desk', mode='plan'))
        self.assertEqual(res['state'], 'failed')
        self.assertIn('regular file', res['output'])

        # 6. Group-writable / world-writable permissions rejected; fixing to 0600 restores service.
        for bad_mode in (0o660, 0o664, 0o666):
            self.write_cfg('projects.json', {'demo': str(self.work_demo)}, mode=bad_mode)
            res, _ = self.start_and_wait(self.make_job(project='demo', mode='plan'))
            self.assertEqual(res['state'], 'failed')
            self.assertIn('group or world writable', res['output'])

        self.assertEqual(self.invocations(), [])

        # Fixing permissions allows execution.
        (self.state_dir / 'projects.json').chmod(0o600)
        res, _ = self.start_and_wait(self.make_job(project='demo', mode='plan'))
        self.assertEqual(res['state'], 'success', res)
        self.assertEqual(len(self.invocations()), 1)

    def test_editable_json_corruption_wrong_types_symlink_and_permissions(self):
        self.write_cfg('projects.json', {'demo': str(self.work_demo)})

        # 1. Dict {"demo": false} or string "my-demo" MUST NOT grant edit via `name in raw`.
        for bad_val in ({'demo': False}, {'demo': True}, 'my-demo-project', 123, None, True):
            self.write_cfg('editable.json', bad_val)
            inv = self.run_node({'op': 'inventory'})
            self.assertEqual(inv['projects'], ['desk', 'demo'])
            self.assertEqual(inv['editable'], {})
            res, _ = self.start_and_wait(self.make_job(project='demo', mode='edit'))
            self.assertEqual(res['state'], 'failed')
            self.assertIn('JSON array', res['output'])

        # 2. Invalid JSON -> inventory fails closed, edit rejected, plan still works.
        self.write_cfg('editable.json', '[broken', raw=True)
        inv = self.run_node({'op': 'inventory'})
        self.assertEqual(inv['editable'], {})
        res, _ = self.start_and_wait(self.make_job(project='demo', mode='edit'))
        self.assertEqual(res['state'], 'failed')
        self.assertIn('invalid JSON', res['output'])

        # 3. Symlink editable.json (valid & broken) rejected.
        real_ed = self.base / 'real-editable.json'
        real_ed.write_text(json.dumps(['demo']), encoding='utf-8')
        real_ed.chmod(0o600)
        ed_path = self.state_dir / 'editable.json'
        ed_path.unlink()
        ed_path.symlink_to(real_ed)
        inv = self.run_node({'op': 'inventory'})
        self.assertEqual(inv['editable'], {})
        res, _ = self.start_and_wait(self.make_job(project='demo', mode='edit'))
        self.assertEqual(res['state'], 'failed')
        self.assertIn('symlink', res['output'])

        ed_path.unlink()
        ed_path.symlink_to(self.base / 'missing-editable.json')
        res, _ = self.start_and_wait(self.make_job(project='demo', mode='edit'))
        self.assertEqual(res['state'], 'failed')
        self.assertIn('symlink', res['output'])

        # 4. Group/world-writable editable.json rejected.
        for bad_mode in (0o660, 0o664, 0o666):
            self.write_cfg('editable.json', ['demo'], mode=bad_mode)
            inv = self.run_node({'op': 'inventory'})
            self.assertEqual(inv['editable'], {})
            res, _ = self.start_and_wait(self.make_job(project='demo', mode='edit'))
            self.assertEqual(res['state'], 'failed')
            self.assertIn('group or world writable', res['output'])

        self.assertEqual(self.invocations(), [])

        # 5. Read-only directory listed in valid editable.json rejected cleanly.
        self.write_cfg('editable.json', ['demo'], mode=0o600)
        self.work_demo.chmod(0o500)
        self.addCleanup(lambda: self.work_demo.chmod(0o700))
        res, _ = self.start_and_wait(self.make_job(project='demo', mode='edit'))
        self.assertEqual(res['state'], 'failed')
        self.assertIn('not writable', res['output'])
        self.assertEqual(self.invocations(), [])

    def test_config_wrong_owner_rejected_unit(self):
        cfg = self.write_cfg('projects.json', {'demo': str(self.work_demo)}, mode=0o600)
        real_fstat = os.fstat

        def fake_fstat(fd):
            st = real_fstat(fd)
            return os.stat_result((
                st.st_mode, st.st_ino, st.st_dev, st.st_nlink,
                0,  # root UID != current non-root user
                st.st_gid, st.st_size, st.st_atime, st.st_mtime, st.st_ctime,
            ))

        with patch.object(node, 'ROOT', self.state_dir), patch.object(os, 'fstat', side_effect=fake_fstat):
            with self.assertRaisesRegex(node.PolicyError, 'owned by current user'):
                node.read_config(cfg, 'projects.json')

    def test_forbidden_path_boundaries_and_symlinks(self):
        (self.state_dir / 'desk').mkdir(mode=0o700, exist_ok=True)
        (self.state_dir / 'adapters').mkdir(mode=0o700, exist_ok=True)
        regular_file = self.home / 'work/not-a-dir.txt'
        regular_file.write_text('hi', encoding='utf-8')
        sym_dir = self.home / 'work/sym-demo'
        sym_dir.symlink_to(self.work_demo)
        sym_root = self.home / 'work/sym-root'
        sym_root.symlink_to('/')

        bad_projects = {
            'p_root': '/',
            'p_home': str(self.home),
            'p_state': str(self.state_dir),
            'p_desk_alias': str(self.state_dir / 'desk'),
            'p_adapters': str(self.state_dir / 'adapters'),
            'p_local': str(self.home / '.local'),
            'p_local_state': str(self.home / '.local/state'),
            'p_missing': str(self.home / 'work/does-not-exist'),
            'p_file': str(regular_file),
            'p_rel': 'work/demo',
            'p_dotdot': str(self.home / 'work/../work/demo'),
            'p_symlink': str(sym_dir),
            'p_symroot': str(sym_root),
            'p_int': 123,
            'p_null': None,
            'p_list': [str(self.work_demo)],
        }
        self.write_cfg('projects.json', bad_projects)
        self.write_cfg('editable.json', list(bad_projects.keys()))

        inv = self.run_node({'op': 'inventory'})
        self.assertEqual(inv['projects'], ['desk'])
        self.assertEqual(inv['editable'], {'desk': False})

        for alias in bad_projects:
            for mode in ('plan', 'edit'):
                res, _ = self.start_and_wait(self.make_job(project=alias, mode=mode))
                self.assertEqual(res['state'], 'failed', f'{alias}/{mode} unexpectedly succeeded: {res}')
                self.assertNotIn(str(self.home), res['output'])
                self.assertNotIn(str(self.base), res['output'])

        self.assertEqual(self.invocations(), [])
        self.assertFalse((self.work_demo / '.edited-marker').exists())

        # Built-in desk replaced by symlink must be rejected.
        self.write_cfg('projects.json', {})
        (self.state_dir / 'desk').rmdir()
        (self.state_dir / 'desk').symlink_to(self.work_demo)
        res, _ = self.start_and_wait(self.make_job(project='desk', mode='plan'))
        self.assertEqual(res['state'], 'failed')
        self.assertIn('desk directory', res['output'])
        self.assertEqual(self.invocations(), [])

        # State directory with unsafe writable permissions must be rejected.
        (self.state_dir / 'desk').unlink()
        self.state_dir.chmod(0o777)
        self.addCleanup(lambda: self.state_dir.chmod(0o700))
        res, _ = self.start_and_wait(self.make_job(project='desk', mode='plan'))
        self.assertEqual(res['state'], 'failed')
        self.assertIn('state directory', res['output'])
        self.assertEqual(self.invocations(), [])

    def _dispatched_worker_req(self, project='demo', mode='edit'):
        job_id = uuid.uuid4().hex
        folder = self.state_dir / job_id
        folder.mkdir(mode=0o700)
        resolved = self.work_demo.resolve(strict=True)
        st = os.stat(resolved)
        req = {
            'op': 'start',
            'id': job_id,
            'job': self.make_job(project=project, mode=mode),
            'cwd': str(resolved),
            'scope': {
                'project': project,
                'mode': mode,
                'cwd': str(resolved),
                'dev': st.st_dev,
                'ino': st.st_ino,
            },
        }
        return req, folder

    def test_worker_prestart_revalidation_toctou(self):
        self.write_cfg('projects.json', {'demo': str(self.work_demo)})
        self.write_cfg('editable.json', ['demo'])

        # Case A: Directory replaced (different inode) between dispatch and worker start.
        req, folder = self._dispatched_worker_req(project='demo', mode='edit')
        backup = self.home / 'work/demo-old'
        self.work_demo.rename(backup)
        self.work_demo.mkdir(mode=0o700)
        self.run_node(req, worker=True)
        result = json.loads((folder / 'result').read_text(encoding='utf-8'))
        self.assertEqual(result['state'], 'failed')
        self.assertIn('workspace changed before start', result['output'])
        self.assertEqual(self.invocations(), [])
        self.assertFalse((self.work_demo / '.edited-marker').exists())
        self.assertFalse((backup / '.edited-marker').exists())

        # Case B: projects.json retargeted to another directory before worker start.
        req, folder = self._dispatched_worker_req(project='demo', mode='edit')
        self.write_cfg('projects.json', {'demo': str(self.work_ro)})
        self.run_node(req, worker=True)
        result = json.loads((folder / 'result').read_text(encoding='utf-8'))
        self.assertEqual(result['state'], 'failed')
        self.assertIn('workspace changed before start', result['output'])
        self.assertEqual(self.invocations(), [])
        self.assertFalse((self.work_ro / '.edited-marker').exists())

        # Restore projects.json.
        self.write_cfg('projects.json', {'demo': str(self.work_demo)})

        # Case C: Edit permission revoked (removed from editable.json) before worker start.
        req, folder = self._dispatched_worker_req(project='demo', mode='edit')
        self.write_cfg('editable.json', [])
        self.run_node(req, worker=True)
        result = json.loads((folder / 'result').read_text(encoding='utf-8'))
        self.assertEqual(result['state'], 'failed')
        self.assertIn('edit permission revoked before start', result['output'])
        self.assertEqual(self.invocations(), [])

        # Case D: editable.json deleted before worker start.
        (self.state_dir / 'editable.json').unlink()
        req, folder = self._dispatched_worker_req(project='demo', mode='edit')
        self.run_node(req, worker=True)
        result = json.loads((folder / 'result').read_text(encoding='utf-8'))
        self.assertEqual(result['state'], 'failed')
        self.assertIn('edit permission revoked before start', result['output'])
        self.assertEqual(self.invocations(), [])

        # Case E: Project dir replaced by symlink before worker start.
        self.write_cfg('editable.json', ['demo'])
        req, folder = self._dispatched_worker_req(project='demo', mode='edit')
        self.work_demo.rmdir()
        self.work_demo.symlink_to(self.work_ro)
        self.run_node(req, worker=True)
        result = json.loads((folder / 'result').read_text(encoding='utf-8'))
        self.assertEqual(result['state'], 'failed')
        self.assertIn('symlink', result['output'])
        self.assertEqual(self.invocations(), [])

        # Case F: Unchanged valid scope succeeds in worker.
        self.work_demo.unlink()
        self.work_demo.mkdir(mode=0o700)
        req, folder = self._dispatched_worker_req(project='demo', mode='edit')
        self.run_node(req, worker=True)
        result = json.loads((folder / 'result').read_text(encoding='utf-8'))
        self.assertEqual(result['state'], 'success', result)
        self.assertEqual(len(self.invocations()), 1)
        self.assertTrue((self.work_demo / '.edited-marker').exists())

    def test_mixed_valid_and_invalid_entries_compat(self):
        # PR #4 compatibility: independent invalid entries in projects.json or editable.json
        # must not hide valid projects/edit entries and must never expand permissions.
        sym_dir = self.home / 'work/sym-mixed'
        sym_dir.symlink_to(self.work_demo)
        self.write_cfg('projects.json', {
            'demo': str(self.work_demo),
            'ro': str(self.work_ro),
            'bad_root': '/',
            'bad_sym': str(sym_dir),
            'bad_rel': 'work/demo',
            'bad_int': 123,
            '../bad-alias': str(self.work_demo),
            'bad name': str(self.work_ro),
        })
        self.write_cfg('editable.json', [
            'demo',
            'desk',
            'bad_root',
            'bad_sym',
            'unregistered',
            '../bad-alias',
            123,
            None,
            {'ro': True},
            ['ro'],
        ])

        inv = self.run_node({'op': 'inventory'})
        self.assertEqual(inv['projects'], ['desk', 'demo', 'ro'])
        self.assertEqual(inv['editable'], {'desk': False, 'demo': True, 'ro': False})
        serialized = json.dumps(inv)
        for hidden in ('bad_root', 'bad_sym', 'bad_rel', 'bad_int', '../bad-alias', 'bad name', 'unregistered'):
            self.assertNotIn(hidden, serialized)

        # Valid entries continue to work according to their own permissions.
        res, _ = self.start_and_wait(self.make_job(project='demo', mode='edit'))
        self.assertEqual(res['state'], 'success', res)
        self.assertTrue((self.work_demo / '.edited-marker').exists())

        res, _ = self.start_and_wait(self.make_job(project='ro', mode='plan'))
        self.assertEqual(res['state'], 'success', res)
        count_before = len(self.invocations())

        # Read-only project, desk, and invalid entries cannot escalate to edit or execute.
        for alias, mode in (
            ('ro', 'edit'),
            ('desk', 'edit'),
            ('bad_root', 'plan'),
            ('bad_root', 'edit'),
            ('bad_sym', 'plan'),
            ('bad_sym', 'edit'),
            ('bad_rel', 'plan'),
            ('bad_int', 'plan'),
        ):
            res, _ = self.start_and_wait(self.make_job(project=alias, mode=mode))
            self.assertEqual(res['state'], 'failed', f'{alias}/{mode} unexpectedly succeeded: {res}')

        self.assertEqual(len(self.invocations()), count_before)
        self.assertFalse((self.work_ro / '.edited-marker').exists())

    def test_popen_boundary_cwd_swap_pinned_to_verified_inode_no_fd_leak(self):
        self.write_cfg('projects.json', {'demo': str(self.work_demo)})
        self.write_cfg('editable.json', ['demo'])

        def live_fds():
            fds = set()
            for name in os.listdir('/proc/self/fd'):
                try:
                    os.readlink(f'/proc/self/fd/{name}')
                    fds.add(int(name))
                except OSError:
                    pass
            return fds

        env_patch = {
            'HOME': str(self.home),
            'PATH': f"{self.home / '.local/bin'}:{os.environ.get('PATH', '/usr/bin:/bin')}",
        }

        # Case 1: Directory swapped right at the Popen boundary (after open_verified_cwd).
        # Because execute() holds the verified dir_fd and enters it via fchdir(dir_fd),
        # the real CLI runs strictly in the verified original inode, never the replacement inode,
        # and neither parent nor child leaks dir_fd.
        orig_st = os.stat(self.work_demo)
        req, folder = self._dispatched_worker_req(project='demo', mode='edit')
        moved_orig = self.home / 'work/demo-verified-moved'
        real_popen = node.sp.Popen
        swap_meta = {}

        def swap_at_popen(*args, **kwargs):
            self.work_demo.rename(moved_orig)
            self.work_demo.mkdir(mode=0o700)
            swap_meta['replacement_st'] = os.stat(self.work_demo)
            return real_popen(*args, **kwargs)

        with patch.object(node, 'ROOT', self.state_dir), \
                patch.dict(os.environ, env_patch, clear=False), \
                patch.object(node.sp, 'Popen', side_effect=swap_at_popen):
            fds_before = live_fds()
            node.worker(req)
            fds_after = live_fds()

        self.assertEqual(fds_after, fds_before, 'parent leaked file descriptors')
        self.assertNotEqual(swap_meta['replacement_st'].st_ino, orig_st.st_ino)
        result = json.loads((folder / 'result').read_text(encoding='utf-8'))
        self.assertEqual(result['state'], 'success', result)
        calls = self.invocations()
        self.assertEqual(len(calls), 1)
        self.assertEqual(calls[0]['cwd_dev'], orig_st.st_dev)
        self.assertEqual(calls[0]['cwd_ino'], orig_st.st_ino)
        self.assertNotEqual(calls[0]['cwd_ino'], swap_meta['replacement_st'].st_ino)
        self.assertTrue((moved_orig / '.edited-marker').exists())
        self.assertFalse((self.work_demo / '.edited-marker').exists())
        self.assertEqual(calls[0]['open_fds'], [0, 1, 2], f"child leaked fds: {calls[0]['fd_targets']}")

        # Case 2: Directory swapped between verify_worker_scope and open_verified_cwd.
        # open_verified_cwd must reject with PolicyError, 0 CLI invocations, and 0 FD leaks.
        req2, folder2 = self._dispatched_worker_req(project='demo', mode='edit')
        moved_second = self.home / 'work/demo-second-moved'
        real_open_verified = node.open_verified_cwd

        def swap_before_open(cwd, scope):
            self.work_demo.rename(moved_second)
            self.work_demo.mkdir(mode=0o700)
            return real_open_verified(cwd, scope)

        with patch.object(node, 'ROOT', self.state_dir), \
                patch.dict(os.environ, env_patch, clear=False), \
                patch.object(node, 'open_verified_cwd', side_effect=swap_before_open):
            fds_before = live_fds()
            node.worker(req2)
            fds_after = live_fds()

        self.assertEqual(fds_after, fds_before, 'parent leaked file descriptors on rejection')
        result2 = json.loads((folder2 / 'result').read_text(encoding='utf-8'))
        self.assertEqual(result2['state'], 'failed')
        self.assertIn('workspace changed before start', result2['output'])
        self.assertEqual(len(self.invocations()), 1)
        self.assertFalse((self.work_demo / '.edited-marker').exists())

    def test_inventory_truthful_for_unavailable_desk_and_readonly_project(self):
        # Replace desk with a symlink and make registered 'app' read-only (0o500).
        desk_path = self.state_dir / 'desk'
        if desk_path.exists() and not desk_path.is_symlink():
            desk_path.rmdir()
        desk_path.symlink_to(self.work_demo)
        self.work_ro.chmod(0o500)
        self.addCleanup(lambda: self.work_ro.chmod(0o700))

        # Exact review scenario: symlinked desk + read-only app listed in editable.json.
        self.write_cfg('projects.json', {'app': str(self.work_ro)})
        self.write_cfg('editable.json', ['app'])
        inv = self.run_node({'op': 'inventory'})
        self.assertEqual(inv['projects'], ['app'])
        self.assertEqual(inv['editable'], {'app': False})

        # Execution matches truthful inventory: desk fails, app edit fails, app plan succeeds.
        res, _ = self.start_and_wait(self.make_job(project='desk', mode='plan'))
        self.assertEqual(res['state'], 'failed')
        self.assertIn('desk directory', res['output'])

        res, _ = self.start_and_wait(self.make_job(project='app', mode='edit'))
        self.assertEqual(res['state'], 'failed')
        self.assertIn('not writable', res['output'])
        self.assertEqual(self.invocations(), [])

        res, _ = self.start_and_wait(self.make_job(project='app', mode='plan'))
        self.assertEqual(res['state'], 'success', res)
        self.assertEqual(len(self.invocations()), 1)

        # Mixed valid/invalid entries + writable demo + read-only app + symlinked desk (PR #4 compat).
        self.write_cfg('projects.json', {
            'app': str(self.work_ro),
            'demo': str(self.work_demo),
            'bad_root': '/',
            '../bad-alias': str(self.work_demo),
        })
        self.write_cfg('editable.json', ['app', 'demo', 'desk', 'bad_root', 123, None])
        inv = self.run_node({'op': 'inventory'})
        self.assertEqual(inv['projects'], ['app', 'demo'])
        self.assertEqual(inv['editable'], {'app': False, 'demo': True})

        res, _ = self.start_and_wait(self.make_job(project='demo', mode='edit'))
        self.assertEqual(res['state'], 'success', res)
        self.assertTrue((self.work_demo / '.edited-marker').exists())

        # Corrupt editable.json stays fail-closed (editable: {}) and rejects all edits.
        self.write_cfg('editable.json', '{corrupt', raw=True)
        inv = self.run_node({'op': 'inventory'})
        self.assertEqual(inv['projects'], ['app', 'demo'])
        self.assertEqual(inv['editable'], {})
        count_before = len(self.invocations())
        res, _ = self.start_and_wait(self.make_job(project='demo', mode='edit'))
        self.assertEqual(res['state'], 'failed')
        self.assertIn('invalid JSON', res['output'])
        self.assertEqual(len(self.invocations()), count_before)


if __name__ == '__main__':
    unittest.main()
