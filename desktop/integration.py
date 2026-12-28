"""UI integration on Linux with local fakes only. Build the desktop core first.
Usage: CHROMIUM=/path/to/chrome FLEET_DEV=/path/to/desktop python3 integration.py
"""
import http.server,json,os,pathlib,subprocess,tempfile,threading,time
from playwright.sync_api import sync_playwright, expect
from pathlib import Path
calls=[]
slow_a_started=threading.Event()
slow_a_release=threading.Event()
slow_a_err_started=threading.Event()
slow_a_err_release=threading.Event()
class Mock(http.server.BaseHTTPRequestHandler):
    def log_message(self,*args): pass
    def do_GET(self):
        if self.path=='/v1-fail/models':
            self.send_response(401)
            self.end_headers()
            self.wfile.write(b'{"error":"RAW_UPSTREAM_BODY_SECRET sk-temp-leak-token Authorization: Bearer"}')
            return
        if self.path=='/v1-slow-a/models':
            slow_a_started.set()
            slow_a_release.wait(5)
            self.send_response(200)
            self.end_headers()
            self.wfile.write(b'{"data":[{"id":"model-a-only"}]}')
            return
        if self.path=='/v1-slow-a-err/models':
            slow_a_err_started.set()
            slow_a_err_release.wait(5)
            self.send_response(401)
            self.end_headers()
            self.wfile.write(b'{"error":"STALE_A_ERROR_SHOULD_NOT_APPEAR"}')
            return
        if self.path=='/v1-b/models':
            self.send_response(200)
            self.end_headers()
            self.wfile.write(b'{"data":[{"id":"model-b-only"}]}')
            return
        assert self.path=='/v1/models', self.path
        self.send_response(200)
        self.end_headers()
        self.wfile.write(b'{"data":[{"id":"fleet-test"}]}')
    def do_POST(self):
        assert self.path=='/v1/chat/completions'
        payload=json.loads(self.rfile.read(int(self.headers['Content-Length'])))
        calls.append(payload)
        last_user=''
        for m in reversed(payload.get('messages') or []):
            if m.get('role')=='user':
                last_user=m.get('content','')
                break
        proposal_replies={
            'PROPOSAL_MULTI_VALID': '这是为你整理的只读检查草案：\n\n```fleet\n'+json.dumps([
                {'Name':'s1','Node':'local','Action':'ask','Agent':'claude','Project':'draft-proj','Model':'claude-sonnet-4-5','Timeout':120,'Prompt':'检查 draft-proj 改动'},
                {'Name':'s2','Node':'local','Action':'health','After':['s1'],'Timeout':45},
                {'Name':'s3','Node':'local','Action':'ask','Agent':'claude','Project':'draft-proj','Model':'claude-haiku-4-5','Timeout':90,'Include':['s1'],'After':['s2'],'Prompt':'根据上一步结果汇总'}
            ],ensure_ascii=False)+'\n```',
            'PROPOSAL_UNKNOWN_PROJ': '```fleet\n'+json.dumps([
                {'Name':'s1','Node':'local','Action':'ask','Agent':'claude','Project':'nonexistent-proj','Timeout':60,'Prompt':'检查未知项目'}
            ],ensure_ascii=False)+'\n```',
            'PROPOSAL_EDIT_MODE': '```fleet\n'+json.dumps([
                {'Name':'s1','Node':'local','Action':'ask','Agent':'claude','Project':'draft-proj','Mode':'edit','Timeout':60,'Prompt':'尝试编辑'}
            ],ensure_ascii=False)+'\n```',
            'PROPOSAL_BAD_TIMEOUT': '```fleet\n'+json.dumps([
                {'Name':'s1','Node':'local','Action':'ask','Agent':'claude','Project':'draft-proj','Timeout':0,'Prompt':'非法超时'}
            ],ensure_ascii=False)+'\n```',
            'PROPOSAL_DUP_STEP': '```fleet\n'+json.dumps([
                {'Name':'s1','Node':'local','Action':'health','Timeout':30},
                {'Name':'s1','Node':'local','Action':'health','Timeout':30}
            ],ensure_ascii=False)+'\n```',
            'PROPOSAL_FWD_DEP': '```fleet\n'+json.dumps([
                {'Name':'s1','Node':'local','Action':'health','After':['s2'],'Timeout':30},
                {'Name':'s2','Node':'local','Action':'health','Timeout':30}
            ],ensure_ascii=False)+'\n```',
            'PROPOSAL_UNKNOWN_NODE': '```fleet\n'+json.dumps([
                {'Name':'s1','Node':'ghost-node','Action':'health','Timeout':30}
            ],ensure_ascii=False)+'\n```',
            'PROPOSAL_VERSION_PROJ': '```fleet\n'+json.dumps([
                {'Name':'s1','Node':'local','Action':'version','Agent':'claude','Project':'draft-proj','Timeout':30}
            ],ensure_ascii=False)+'\n```',
            'PROPOSAL_HEALTH_PROJ': '```fleet\n'+json.dumps([
                {'Name':'s1','Node':'local','Action':'health','Project':'draft-proj','Timeout':30}
            ],ensure_ascii=False)+'\n```',
            'PROPOSAL_NODE_SCOPED_VALID': '```fleet\n'+json.dumps([
                {'Name':'s1','Node':'local','Action':'version','Agent':'claude','Timeout':35},
                {'Name':'s2','Node':'local','Action':'health','Project':'desk','After':['s1'],'Timeout':25}
            ],ensure_ascii=False)+'\n```',
            'PROPOSAL_LEGACY_MIN': '```fleet\n'+json.dumps([
                {'Name':'s1','Node':'local','Action':'ask','Agent':'claude','Prompt':'旧草案检查'}
            ],ensure_ascii=False)+'\n```',
        }
        chunks=['**收到**','，已按要求回复。','<img src=x onerror=alert(1)>']
        for key,reply in proposal_replies.items():
            if key in last_user:
                chunks=[reply]
                break
        self.send_response(200)
        self.send_header('Content-Type','text/event-stream')
        self.end_headers()
        for msg in chunks:
            self.wfile.write(('data: '+json.dumps(dict(choices=[dict(delta=dict(content=msg))]))+'\n\n').encode())
            self.wfile.flush()
        self.wfile.write(b'data: [DONE]\n\n')
def run():
    server=http.server.ThreadingHTTPServer(('127.0.0.1',0),Mock)
    threading.Thread(target=server.serve_forever,daemon=True).start()
    with sync_playwright() as pw,tempfile.TemporaryDirectory() as tmp:
        chromium=os.environ.get('CHROMIUM')
        launch_kwargs={'args':['--no-sandbox']}
        if chromium:
            launch_kwargs['executable_path']=chromium
        browser=pw.chromium.launch(**launch_kwargs)
        p=None
        proc=None
        current_url=''
        errors=[]
        bin_dir=Path(tmp)/"bin"
        bin_dir.mkdir()
        sig_dir=Path(tmp)/"live-signals"
        sig_dir.mkdir()
        for app in ("codex","agy","opencode"):
            target=bin_dir/app
            target.write_text("#!/bin/sh\necho test-version\n")
            target.chmod(0o700)
        fake_claude=bin_dir/"claude"
        fake_claude.write_text("""#!/usr/bin/env python3
import json, os, pathlib, sys, time
if "--version" in sys.argv:
    print("test-version")
    sys.exit(0)
prompt = sys.stdin.read()
trace = os.environ.get("CLAUDE_TRACE")
if trace:
    with open(trace, "a", encoding="utf-8") as f:
        f.write(json.dumps({"cwd": os.getcwd(), "argv": sys.argv[1:], "prompt": prompt}) + chr(10))
raw = prompt.strip()
key = raw.split()[0] if raw else ""
if key in ("UI_PHASED", "UI_QUIET", "UI_ISO_A", "UI_ISO_B", "UI_CANCEL"):
    sig_dir = pathlib.Path(os.environ["FLEET_UI_SIG_DIR"])
    def touch(name):
        (sig_dir / name).write_text("ok")
    def wait_for(name, timeout=15.0):
        deadline = time.time() + timeout
        p = sig_dir / name
        while time.time() < deadline:
            if p.exists():
                return True
            time.sleep(0.02)
        return False
    touch(key + ".started")
    if key == "UI_PHASED":
        if not wait_for("UI_PHASED.emit"): sys.exit(2)
        sys.stderr.write("harmless activity RAW_STDERR_SECRET_UI_999\\n")
        sys.stderr.flush()
        touch("UI_PHASED.emitted")
        if not wait_for("UI_PHASED.finish"): sys.exit(3)
        print(json.dumps({"result": "ui-phased-done"}))
        sys.exit(0)
    if key == "UI_QUIET":
        if not wait_for("UI_QUIET.finish"): sys.exit(4)
        print(json.dumps({"result": "ui-quiet-done"}))
        sys.exit(0)
    if key == "UI_ISO_A":
        if not wait_for("UI_ISO_A.emit"): sys.exit(5)
        sys.stderr.write("iso-a harmless activity\\n")
        sys.stderr.flush()
        touch("UI_ISO_A.emitted")
        if not wait_for("UI_ISO_A.finish"): sys.exit(6)
        print(json.dumps({"result": "ui-iso-a-done"}))
        sys.exit(0)
    if key == "UI_ISO_B":
        if not wait_for("UI_ISO_B.finish"): sys.exit(7)
        print(json.dumps({"result": "ui-iso-b-done"}))
        sys.exit(0)
    if key == "UI_CANCEL":
        time.sleep(30)
        sys.exit(0)
if key == "RETRY_UI_A":
    print(json.dumps({"result": "RETRY_UI_RECEIPT_A_OK"}))
    sys.exit(0)
if key == "RETRY_UI_B":
    sig_dir = pathlib.Path(os.environ["FLEET_UI_SIG_DIR"])
    marker = sig_dir / "retry_ui_b.failed_once"
    if not marker.exists():
        marker.write_text("1")
        sys.stderr.write("transient retry step b error\\n")
        sys.exit(1)
    print(json.dumps({"result": "RETRY_UI_RECEIPT_B_OK"}))
    sys.exit(0)
if key == "RETRY_UI_C":
    print(json.dumps({"result": "RETRY_UI_RECEIPT_C_OK"}))
    sys.exit(0)
if "FAIL_STEP_MARKER" in raw:
    sys.stderr.write("RAW_ERR_SECRET_MARKER_8821\\n")
    sys.exit(1)
print(json.dumps({"result": "SYNTHETIC_OUTPUT_PRIVACY_MARKER_7741 completed"}))
""")
        fake_claude.chmod(0o700)
        fake_ssh=bin_dir/"ssh"
        fake_ssh.write_text("""#!/usr/bin/env python3
import json, sys
req = json.load(sys.stdin)
alias = sys.argv[-2]
if alias == "host-bad-stderr":
    sys.stderr.write("Permission denied (publickey) -----BEGIN OPENSSH PRIVATE KEY----- SECRET_SSH_KEY\\n")
    sys.exit(255)
if alias == "host-bad-bridge":
    print(json.dumps({"error": "RAW_BRIDGE_SECRET_999"}))
    sys.exit(0)
if alias == "host-alpha":
    if req["op"] == "nodes":
        print(json.dumps({"alpha": {"freeMiB": 20480, "load1": 0.2, "agents": ["claude"], "projects": ["desk"]}}))
    elif req["op"] == "list":
        print(json.dumps([]))
    sys.exit(0)
if alias == "mock-ctrl":
    assert sys.argv[-1] == "cd /opt/iis-fleet && python3 desktop_bridge.py"
    if req["op"] == "nodes":
        print(json.dumps({
            "alpha": {
                "agents": ["agy"],
                "adapters": [],
                "processes": {"agy": 0},
                "projects": ["desk", "editable-app", "readonly-app"],
                "editable": {"desk": False, "editable-app": True, "readonly-app": False, "unregistered-secret": True},
                "freeMiB": 2048,
                "load1": 0.12
            },
            "legacy": {
                "agents": ["agy"],
                "adapters": [],
                "processes": {"agy": 0},
                "projects": ["desk", "old-app"],
                "freeMiB": 1024,
                "load1": 0.05
            },
            "badcap": {
                "agents": ["agy"],
                "adapters": [],
                "processes": {"agy": 0},
                "projects": ["desk", "broken-app"],
                "editable": {"broken-app": "yes"},
                "freeMiB": 1024,
                "load1": 0.02
            },
            "offline": {
                "state": "uncertain",
                "output": "SSH/runner unavailable"
            }
        }))
    elif req["op"] == "list":
        print("[]")
    else:
        sys.exit(1)
    sys.exit(0)
sys.exit(1)
""")
        fake_ssh.chmod(0o700)
        claude_trace=Path(tmp)/"claude-trace.jsonl"
        env=dict(os.environ,FLEET_TEST_DIR=tmp,CLAUDE_TRACE=str(claude_trace),FLEET_UI_SIG_DIR=str(sig_dir),PATH=str(bin_dir)+":"+os.environ['PATH'])
        def boot():
            nonlocal p,proc,current_url
            proc=subprocess.Popen([os.environ.get('FLEET_DEV','/tmp/fleet-dev')],env=env,stdout=subprocess.PIPE,text=True)
            url=proc.stdout.readline().strip()
            current_url=url
            p=browser.new_page(viewport={'width':1320,'height':820})
            p.set_default_timeout(4000)
            p.on('pageerror',lambda e:errors.append(str(e)))
            p.goto(url)
            p.locator('#prompt').wait_for()
        def stop():
            nonlocal p,proc
            if p is not None and not p.is_closed():
                p.close()
            p=None
            if proc is not None and proc.poll() is None:
                proc.terminate();proc.wait(5)
            proc=None
        def click(k,root=''):
            p.locator(root+' [data-act="'+k+'"]').first.click()
        def go(tab):
            p.locator('#side .nav[data-arg="'+tab+'"]').click()
        def chat(text):
            p.locator('#prompt').fill(text);p.locator('#prompt').press('Enter')
            expect(p.locator('[data-act=send]')).to_be_visible(timeout=5000)
            p.wait_for_timeout(180)
        try:
            boot()
            chat('记住：我喜欢鲈鱼')
            expect(p.locator('#rail')).to_contain_text('我喜欢鲈鱼')
            chat('/状态')
            expect(p.locator('#stream')).to_contain_text('本机')
            go('memory');click('memEdit','#memCards');p.locator('#memoryText').fill('我喜欢红烧鲈鱼');click('saveMemo')
            expect(p.locator('#memCards')).to_contain_text('我喜欢红烧鲈鱼')
            # Decoupled SSH setup while API is incomplete
            go('settings')
            p.locator('[name=Chat]').select_option('api')
            p.locator('[name=Alias]').fill('host-alpha')
            click('connect')
            expect(p.locator('#toast')).to_contain_text('已连接并保存控制端')
            expect(p.locator('#sshSection')).to_contain_text('已保存 host-alpha')
            expect(p.locator('[name=Chat]')).to_have_value('api')
            # SSH failure preserves previous alias & cache and sanitizes raw errors
            p.locator('[name=Alias]').fill('host-bad-stderr')
            click('connect')
            expect(p.locator('#toast')).to_contain_text('Permission denied')
            toast_text=p.locator('#toast').inner_text()
            assert 'OPENSSH PRIVATE KEY' not in toast_text and 'SECRET_SSH_KEY' not in toast_text, toast_text
            p.locator('[name=Alias]').fill('host-bad-bridge')
            click('connect')
            expect(p.locator('#toast')).to_contain_text('控制端返回异常')
            assert 'RAW_BRIDGE_SECRET_999' not in p.locator('#toast').inner_text()
            expect(p.locator('#sshSection')).to_contain_text('已保存 host-alpha')
            # API model fetch failure does not save, does not reset Chat, keeps inputs, and sanitizes raw errors
            p.locator('[name=Base]').fill('http://127.0.0.1:'+str(server.server_port)+'/v1-fail')
            p.locator('[name=Key]').fill('sk-temp-leak-token')
            p.locator('[name=Chat]').select_option('api')
            click('models')
            expect(p.locator('#toast')).to_contain_text('HTTP 401')
            toast_text=p.locator('#toast').inner_text()
            for forbidden in ('RAW_UPSTREAM_BODY_SECRET','sk-temp-leak-token','Bearer'):
                assert forbidden not in toast_text, toast_text
            expect(p.locator('[name=Base]')).to_have_value('http://127.0.0.1:'+str(server.server_port)+'/v1-fail')
            expect(p.locator('[name=Key]')).to_have_value('sk-temp-leak-token')
            expect(p.locator('[name=Chat]')).to_have_value('api')
            # Refresh page -> failed API candidate was not persisted, previous SSH alias remains
            p.reload();p.locator('#prompt').wait_for();go('settings')
            expect(p.locator('[name=Base]')).to_have_value('')
            expect(p.locator('[name=Alias]')).to_have_value('host-alpha')
            # Stale model-fetch protection: changed draft discards slow A success and slow A error
            base_a='http://127.0.0.1:'+str(server.server_port)+'/v1-slow-a'
            base_a_err='http://127.0.0.1:'+str(server.server_port)+'/v1-slow-a-err'
            base_b='http://127.0.0.1:'+str(server.server_port)+'/v1-b'
            slow_a_started.clear();slow_a_release.clear()
            p.locator('[name=Base]').fill(base_a)
            click('models')
            assert slow_a_started.wait(3),'slow A request did not start'
            p.locator('[name=Base]').fill(base_b)
            slow_a_release.set()
            p.wait_for_timeout(200)
            expect(p.locator('#dialog')).not_to_be_visible()
            assert p.locator('#modelList option').count()==0
            expect(p.locator('[name=Base]')).to_have_value(base_b)
            expect(p.locator('[name=Model]')).to_have_value('')
            slow_a_err_started.clear();slow_a_err_release.clear()
            p.locator('[name=Base]').fill(base_a_err)
            click('models')
            assert slow_a_err_started.wait(3),'slow A error request did not start'
            p.locator('[name=Base]').fill(base_b)
            slow_a_err_release.set()
            p.wait_for_timeout(200)
            expect(p.locator('#dialog')).not_to_be_visible()
            expect(p.locator('#toast')).not_to_have_class('visible')
            # Out-of-order concurrent fetches: B finishes before slow A; late A success does not overwrite B
            slow_a_started.clear();slow_a_release.clear()
            p.locator('[name=Base]').fill(base_a)
            click('models')
            assert slow_a_started.wait(3),'slow A concurrent request did not start'
            p.locator('[name=Base]').fill(base_b)
            click('models')
            expect(p.locator('#dialog')).to_be_visible()
            expect(p.locator('#available')).to_contain_text('model-b-only')
            slow_a_release.set()
            p.wait_for_timeout(200)
            expect(p.locator('#dialog')).to_be_visible()
            expect(p.locator('#available')).to_contain_text('model-b-only')
            assert 'model-a-only' not in p.locator('#available').inner_text()
            click('pickModel','#available')
            expect(p.locator('[name=Base]')).to_have_value(base_b)
            expect(p.locator('[name=Model]')).to_have_value('model-b-only')
            p.reload();p.locator('#prompt').wait_for();go('settings')
            expect(p.locator('[name=Base]')).to_have_value(base_b)
            expect(p.locator('[name=Model]')).to_have_value('model-b-only')
            # Out-of-order late A error does not inject alert into B's open modal
            slow_a_err_started.clear();slow_a_err_release.clear()
            p.locator('[name=Base]').fill(base_a_err)
            click('models')
            assert slow_a_err_started.wait(3),'slow A concurrent error request did not start'
            p.locator('[name=Base]').fill(base_b)
            click('models')
            expect(p.locator('#dialog')).to_be_visible()
            expect(p.locator('#available')).to_contain_text('model-b-only')
            slow_a_err_release.set()
            p.wait_for_timeout(200)
            assert p.locator('#dialog .alertNote').count()==0
            expect(p.locator('#available')).to_contain_text('model-b-only')
            # Choice revalidation: mutating Base after modal opens prevents saving mismatched (new Base, old model)
            p.locator('#apiSection [name=Base]').evaluate('(el,v)=>{el.value=v}','http://127.0.0.1:'+str(server.server_port)+'/v1')
            click('pickModel','#available')
            expect(p.locator('#dialog')).not_to_be_visible()
            expect(p.locator('#toast')).to_contain_text('接口地址或密钥已变更')
            p.reload();p.locator('#prompt').wait_for();go('settings')
            expect(p.locator('[name=Base]')).to_have_value(base_b)
            expect(p.locator('[name=Model]')).to_have_value('model-b-only')
            # Configure API even when SSH input holds invalid unsaved text
            p.locator('[name=Alias]').fill('bad host --option')
            p.locator('[name=Base]').fill('http://127.0.0.1:'+str(server.server_port)+'/v1')
            p.locator('[name=Chat]').select_option('api')
            click('models')
            click('pickModel')
            expect(p.locator('[name=Model]')).to_have_value('fleet-test')
            expect(p.locator('[name=Alias]')).to_have_value('bad host --option')
            p.wait_for_timeout(180)
            if os.environ.get('SCREENSHOT_DIR'):
                p.reload();p.locator('#prompt').wait_for();go('settings')
                p.screenshot(path=os.path.join(os.environ['SCREENSHOT_DIR'],'settings-light.png'))
            go('hosts')
            expect(p.locator('#view')).to_contain_text('alpha')
            go('chat')
            chat('我爱吃什么鱼？')
            expect(p.locator('.msg .bubble strong').last).to_have_text('收到')
            assert not p.locator('.bubble img').count()
            assert '红烧鲈鱼' in calls[-1]['messages'][0]['content']
            p.locator('#prompt').fill('重启后还在的草稿')
            p.wait_for_timeout(450);stop();boot()
            expect(p.locator('#prompt')).to_have_value('重启后还在的草稿')
            expect(p.locator('#stream')).to_contain_text('我爱吃什么鱼')
            go('settings')
            expect(p.locator('[name=Base]')).to_have_value('http://127.0.0.1:'+str(server.server_port)+'/v1')
            expect(p.locator('[name=Model]')).to_have_value('fleet-test')
            expect(p.locator('[name=Alias]')).to_have_value('host-alpha')
            go('chat')
            chat('这次是接着聊吗')
            assert '我爱吃什么鱼' in json.dumps(calls[-1],ensure_ascii=False)
            click('history');p.locator('#historySearch').fill('鱼')
            click('jump');expect(p.locator('#dialog')).not_to_be_visible()
            p.screenshot(path=tmp+'/chat.png')
            p.locator('#prompt').fill('@local/agy 按原文检查此次改动')
            p.locator('#prompt').press('Enter')
            expect(p.locator('[name=Prompt]')).to_have_value('按原文检查此次改动')
            assert len(calls)==2,'quick routing called model'
            go('hosts');click('addProject')
            work=Path(tmp).parent/('project-'+Path(tmp).name)
            work.mkdir()
            p.locator('[name=ProjectName]').fill('my-work')
            p.locator('[name=Path]').fill(str(work));click('saveProject')
            expect(p.locator('.projectList')).to_contain_text('my-work')
            click('dropProject');click('confirm')
            expect(p.locator('.projectList')).not_to_contain_text('my-work')
            work.rmdir()
            click('health')
            click('addStep');p.locator('[data-step="1"] [name=Action]').select_option('health')
            p.locator('[name=dep0]').select_option('after')
            click('saveTemplate')
            expect(p.locator('#toast')).to_have_text('已保存为模板')
            click('review');click('confirm')
            expect(p.locator('dialog')).to_contain_text('已完成',timeout=6500)
            first_run_id=p.locator('#dialog').get_attribute('data-run')
            assert first_run_id,'missing data-run on detail dialog'
            click('resultChat');expect(p.locator('#prompt')).to_have_value(__import__('re').compile('请帮我看一下'))
            # Concise clickable local run brief appears in persistent chat and opens exact run
            expect(p.locator('.runBrief[data-arg="'+first_run_id+'"]')).to_contain_text('已完成')
            expect(p.locator('.runBrief[data-arg="'+first_run_id+'"]')).to_contain_text('共 2/2 步成功')
            p.locator('.runBrief[data-arg="'+first_run_id+'"]').click()
            expect(p.locator('#dialog')).to_be_visible()
            assert p.locator('#dialog').get_attribute('data-run')==first_run_id
            click('close')
            go('runs');click('detail','#runRows');click('reuse')
            assert p.locator('.step').count()==2
            p.locator('#loopYes').check();click('review')
            expect(p.locator('dialog')).to_contain_text('共 2 轮')
            click('confirm')
            expect(p.locator('.cycle')).to_contain_text('1 / 2',timeout=6000)
            click('stopLoop');click('confirm')
            expect(p.locator('.cycle')).to_contain_text('已取消',timeout=5000)
            # Real UI workflow with synthetic output privacy marker: never in chat brief or model calls, inspectable on demand in detail
            calls_before_brief=len(calls)
            go('build');click('reset')
            p.locator('#jobTitle').fill('隐私检查任务')
            p.locator('[data-step="0"] [name=Agent]').select_option('claude')
            p.locator('[data-step="0"] [name=Prompt]').fill('请检查当前状态')
            click('review');click('confirm')
            expect(p.locator('dialog')).to_contain_text('已完成',timeout=6500)
            privacy_run_id=p.locator('#dialog').get_attribute('data-run')
            click('close')
            go('chat')
            expect(p.locator('.runBrief[data-arg="'+privacy_run_id+'"]')).to_contain_text('隐私检查任务')
            expect(p.locator('.runBrief[data-arg="'+privacy_run_id+'"]')).to_contain_text('共 1/1 步成功')
            assert 'SYNTHETIC_OUTPUT_PRIVACY_MARKER_7741' not in p.locator('#stream').inner_text()
            assert len(calls)==calls_before_brief,'run brief must not call external model'
            p.locator('.runBrief[data-arg="'+privacy_run_id+'"]').click()
            expect(p.locator('#dialog')).to_be_visible()
            assert p.locator('#dialog').get_attribute('data-run')==privacy_run_id
            expect(p.locator('#dialog')).to_contain_text('SYNTHETIC_OUTPUT_PRIVACY_MARKER_7741')
            click('close')
            # Real UI failing 2-step workflow: truthful failure brief + bounded privacy-preserving resultChat draft
            go('build');click('reset')
            p.locator('#jobTitle').fill('两步异常测试')
            p.locator('[data-step="0"] [name=Agent]').select_option('claude')
            p.locator('[data-step="0"] [name=Prompt]').fill('step1 private check')
            click('addStep')
            p.locator('[data-step="1"] [name=Agent]').select_option('claude')
            p.locator('[data-step="1"] [name=Prompt]').fill('trigger FAIL_STEP_MARKER')
            p.locator('[data-step="1"] [name=dep0]').select_option('after')
            click('review');click('confirm')
            expect(p.locator('dialog')).to_contain_text('失败',timeout=6500)
            fail_run_id=p.locator('#dialog').get_attribute('data-run')
            # Local details retain raw output on demand
            expect(p.locator('#dialog')).to_contain_text('SYNTHETIC_OUTPUT_PRIVACY_MARKER_7741')
            # details -> 带回对话 produces bounded status/count/step-number-only draft (no raw output, commands, or title)
            click('resultChat')
            draft_val=p.locator('#prompt').input_value()
            assert '请帮我看一下这次任务的结果：状态 失败' in draft_val, draft_val
            assert '1/2 步成功' in draft_val and '第 2 步（失败）' in draft_val, draft_val
            assert len(draft_val)<=240, draft_val
            for forbidden in ('SYNTHETIC_OUTPUT_PRIVACY_MARKER_7741','FAIL_STEP_MARKER','RAW_ERR_SECRET_MARKER_8821','两步异常测试','claude','step1 private check'):
                assert forbidden not in draft_val, (forbidden,draft_val)
            # Sending that draft transfers only bounded status/count/step-number text, never raw CLI output
            calls_before_send=len(calls)
            click('send')
            expect(p.locator('[data-act=send]')).to_be_visible(timeout=5000)
            p.wait_for_timeout(180)
            assert len(calls)==calls_before_send+1
            sent_payload=json.dumps(calls[-1],ensure_ascii=False)
            for forbidden in ('SYNTHETIC_OUTPUT_PRIVACY_MARKER_7741','FAIL_STEP_MARKER','RAW_ERR_SECRET_MARKER_8821'):
                assert forbidden not in sent_payload, (forbidden,sent_payload)
            fail_brief=p.locator('.runBrief[data-arg="'+fail_run_id+'"]')
            expect(fail_brief).to_contain_text('两步异常测试')
            expect(fail_brief).to_contain_text('失败')
            expect(fail_brief).to_contain_text('1/2 步成功')
            expect(fail_brief).to_contain_text('首个异常：第 2 步（失败）')
            assert 'FAIL_STEP_MARKER' not in p.locator('#stream').inner_text()
            assert 'RAW_ERR_SECRET_MARKER_8821' not in p.locator('#stream').inner_text()
            assert 'SYNTHETIC_OUTPUT_PRIVACY_MARKER_7741' not in p.locator('#stream').inner_text()
            # Real untitled ask workflow: private prompt is NOT repeated verbatim as chat card title, exact RunID link preserved
            go('build');click('reset')
            p.locator('[data-step="0"] [name=Agent]').select_option('claude')
            p.locator('[data-step="0"] [name=Prompt]').fill('SYNTHETIC_PRIVATE_PROMPT_6612 inspect credentials')
            click('review');click('confirm')
            expect(p.locator('dialog')).to_contain_text('已完成',timeout=6500)
            untitled_run_id=p.locator('#dialog').get_attribute('data-run')
            click('close')
            go('chat')
            untitled_brief=p.locator('.runBrief[data-arg="'+untitled_run_id+'"]')
            expect(untitled_brief).to_contain_text('Agent 任务')
            expect(untitled_brief).to_contain_text('共 1/1 步成功')
            assert 'SYNTHETIC_PRIVATE_PROMPT_6612' not in p.locator('#stream').inner_text()
            untitled_brief.click()
            expect(p.locator('#dialog')).to_be_visible()
            assert p.locator('#dialog').get_attribute('data-run')==untitled_run_id
            expect(p.locator('#dialog')).to_contain_text('SYNTHETIC_OUTPUT_PRIVACY_MARKER_7741')
            click('close')
            # Two different real loop IDs with identical title and steps each report their round-1 result without false suppression/recovery
            for loop_idx in range(2):
                go('build');click('reset')
                p.locator('#jobTitle').fill('同计划双循环测试')
                p.locator('[data-step="0"] [name=Action]').select_option('health')
                p.locator('#loopYes').check()
                click('review');click('confirm')
                expect(p.locator('.cycle',has_text='同计划双循环测试').nth(0)).to_contain_text('1 / 2',timeout=6000)
                p.locator('.cycle',has_text='同计划双循环测试').locator('[data-act=stopLoop]').first.click()
                click('confirm')
                expect(p.locator('.cycle',has_text='同计划双循环测试').nth(0)).to_contain_text('已取消',timeout=5000)
            go('chat')
            dup_loop_briefs=p.locator('.runBrief',has_text='同计划双循环测试 · 第 1/2 轮')
            expect(dup_loop_briefs).to_have_count(2)
            loop_run_ids=[dup_loop_briefs.nth(0).get_attribute('data-arg'),dup_loop_briefs.nth(1).get_attribute('data-arg')]
            assert loop_run_ids[0] and loop_run_ids[1] and loop_run_ids[0]!=loop_run_ids[1], loop_run_ids
            for idx in range(2):
                assert '已恢复' not in dup_loop_briefs.nth(idx).inner_text()
                dup_loop_briefs.nth(idx).click()
                expect(p.locator('#dialog')).to_be_visible()
                assert p.locator('#dialog').get_attribute('data-run')==loop_run_ids[idx]
                click('close')
            brief_count_before_reload=p.locator('.runBrief').count()
            if os.environ.get('FLEET_SCREENSHOT_DIR'):
                Path(os.environ['FLEET_SCREENSHOT_DIR']).mkdir(parents=True,exist_ok=True)
                p.screenshot(path=str(Path(os.environ['FLEET_SCREENSHOT_DIR'])/'chat-run-briefs-light.png'))
            fail_brief.click()
            expect(p.locator('#dialog')).to_be_visible()
            assert p.locator('#dialog').get_attribute('data-run')==fail_run_id
            if os.environ.get('FLEET_SCREENSHOT_DIR'):
                p.screenshot(path=str(Path(os.environ['FLEET_SCREENSHOT_DIR'])/'chat-run-brief-detail.png'))
            click('close')
            # Reload and full backend reopen preserve exact brief count, privacy, and links without duplicates
            p.reload();p.locator('#prompt').wait_for()
            assert p.locator('.runBrief').count()==brief_count_before_reload
            stop();boot()
            assert p.locator('.runBrief').count()==brief_count_before_reload
            expect(p.locator('.runBrief',has_text='同计划双循环测试 · 第 1/2 轮')).to_have_count(2)
            stream_after_reopen=p.locator('#stream').inner_text()
            for forbidden in ('SYNTHETIC_PRIVATE_PROMPT_6612','SYNTHETIC_OUTPUT_PRIVACY_MARKER_7741','FAIL_STEP_MARKER','RAW_ERR_SECRET_MARKER_8821'):
                assert forbidden not in stream_after_reopen, forbidden
            p.locator('.runBrief[data-arg="'+untitled_run_id+'"]').click()
            expect(p.locator('#dialog')).to_be_visible()
            assert p.locator('#dialog').get_attribute('data-run')==untitled_run_id
            click('close')
            go('settings')
            p.locator('[name=Theme]').select_option('dark');click('saveSettings')
            expect(p.locator('html')).to_have_attribute('data-theme','dark')
            if os.environ.get('SCREENSHOT_DIR'):
                p.screenshot(path=os.path.join(os.environ['SCREENSHOT_DIR'],'settings-dark.png'))
            # Explicit disconnect SSH clears alias while keeping API settings
            click('disconnect');click('confirm')
            expect(p.locator('#sshSection')).to_contain_text('未配置')
            expect(p.locator('[name=Base]')).to_have_value('http://127.0.0.1:'+str(server.server_port)+'/v1')
            go('memory');click('forget','#memCards');click('confirm')
            expect(p.locator('#memCards')).to_contain_text('还没有长期记忆')
            go('settings');click('diagnose')
            expect(p.locator('dialog')).to_contain_text('test-version')
            click('close');click('export');click('confirm');expect(p.locator('dialog')).to_contain_text('导出完成')
            click('close')
            assert len(list(Path(tmp).glob('Fleet-*.json')))==1
            go('settings')
            p.locator('[name=Alias]').fill('mock-ctrl')
            click('connect')
            expect(p.locator('#toast')).to_contain_text('已连接并保存控制端',timeout=5000)
            go('hosts')
            expect(p.locator('.hosts')).to_contain_text('editable-app（可编辑）')
            expect(p.locator('.hosts')).to_contain_text('readonly-app（只读）')
            expect(p.locator('.hosts')).to_contain_text('old-app（状态未知）')
            expect(p.locator('.hosts')).to_contain_text('broken-app（状态未知）')
            assert 'unregistered-secret' not in p.locator('.hosts').inner_text()
            if os.environ.get('FLEET_SCREENSHOT_DIR'):
                p.screenshot(path=str(Path(os.environ['FLEET_SCREENSHOT_DIR'])/'hosts-capabilities.png'))
            # Local deliberately editable project keeps working
            local_edit_dir=Path(tmp).parent/('edit-'+Path(tmp).name)
            local_edit_dir.mkdir()
            click('addProject')
            p.locator('[name=ProjectName]').fill('local-edit')
            p.locator('[name=Path]').fill(str(local_edit_dir))
            p.locator('#dialog [name=Edit]').check()
            click('saveProject')
            expect(p.locator('.projectList')).to_contain_text('local-edit')
            go('build');click('reset')
            p.locator('[name=Project]').select_option('local-edit')
            expect(p.locator('[name=Project] option[value="local-edit"]')).to_have_text('local-edit · 可编辑')
            expect(p.locator('[name=Mode] option[value="edit"]')).to_have_count(1)
            p.locator('[name=Mode]').select_option('edit')
            expect(p.locator('[name=Mode]')).to_have_value('edit')
            # Remote editable project shows eligibility, switching to read-only resets edit to plan
            p.locator('[name=Node]').select_option('alpha')
            expect(p.locator('[name=Project] option[value="desk"]')).to_have_text('desk · 只读')
            expect(p.locator('[name=Project] option[value="editable-app"]')).to_have_text('editable-app · 可编辑')
            expect(p.locator('[name=Project] option[value="readonly-app"]')).to_have_text('readonly-app · 只读')
            p.locator('[name=Project]').select_option('editable-app')
            expect(p.locator('[name=Mode] option[value="edit"]')).to_have_count(1)
            p.locator('[name=Mode]').select_option('edit')
            expect(p.locator('[name=Mode]')).to_have_value('edit')
            if os.environ.get('FLEET_SCREENSHOT_DIR'):
                p.screenshot(path=str(Path(os.environ['FLEET_SCREENSHOT_DIR'])/'builder-editable.png'))
            p.locator('[name=Project]').select_option('readonly-app')
            expect(p.locator('[name=Mode]')).to_have_value('plan')
            expect(p.locator('[name=Mode] option[value="edit"]')).to_have_count(0)
            expect(p.locator('.step')).to_contain_text('仅计划模式 · 只读')
            if os.environ.get('FLEET_SCREENSHOT_DIR'):
                p.screenshot(path=str(Path(os.environ['FLEET_SCREENSHOT_DIR'])/'builder-readonly.png'))
            # Legacy runner (missing editable map) and malformed capability remain explicitly plan-only
            p.locator('[name=Node]').select_option('legacy')
            p.locator('[name=Project]').select_option('old-app')
            expect(p.locator('[name=Project] option[value="old-app"]')).to_have_text('old-app · 状态未知')
            expect(p.locator('[name=Mode]')).to_have_value('plan')
            expect(p.locator('[name=Mode] option[value="edit"]')).to_have_count(0)
            expect(p.locator('.step')).to_contain_text('仅计划模式 · 状态未知')
            if os.environ.get('FLEET_SCREENSHOT_DIR'):
                p.screenshot(path=str(Path(os.environ['FLEET_SCREENSHOT_DIR'])/'builder-unknown.png'))
            p.locator('[name=Node]').select_option('badcap')
            p.locator('[name=Project]').select_option('broken-app')
            expect(p.locator('[name=Project] option[value="broken-app"]')).to_have_text('broken-app · 状态未知')
            expect(p.locator('[name=Mode]')).to_have_value('plan')
            expect(p.locator('[name=Mode] option[value="edit"]')).to_have_count(0)
            go('hosts');click('dropProject');click('confirm')
            local_edit_dir.rmdir()
            # Live progress UI acceptance: before/after output -> completion, quiet task, two-task isolation + disclosure scoping + reload, cancel
            def wait_sig(name, timeout=8.0):
                deadline=time.time()+timeout
                target=sig_dir/name
                while time.time()<deadline:
                    if target.exists():
                        return
                    time.sleep(0.02)
                raise AssertionError('timed out waiting for signal '+name)
            def send_sig(name):
                (sig_dir/name).write_text('go')
            def start_local_claude_task(title_text, prompt_text):
                go('build');click('reset')
                p.locator('#jobTitle').fill(title_text)
                p.locator('[name=Node]').select_option('local')
                p.locator('[name=Agent]').select_option('claude')
                p.locator('[name=Prompt]').fill(prompt_text)
                click('review');click('confirm')
                expect(p.locator('#dialog')).to_be_visible(timeout=5000)
            live_shot_dir=os.environ.get('FLEET_LIVE_SCREENSHOT_DIR')
            if live_shot_dir:
                Path(live_shot_dir).mkdir(parents=True,exist_ok=True)
            # 1. Phased output: before output -> after output -> completed
            start_local_claude_task('实时进度验收','UI_PHASED PROMPT_SECRET_UI_888')
            wait_sig('UI_PHASED.started')
            expect(p.locator('#dialog .liveProgress')).to_be_visible(timeout=5000)
            expect(p.locator('#dialog .liveProgress')).to_contain_text('尚未收到输出')
            expect(p.locator('#dialog .liveProgress')).to_contain_text('当前步骤 s1')
            expect(p.locator('#dialog .liveProgress')).to_contain_text('启动于')
            expect(p.locator('#dialog .liveProgress')).to_contain_text('已运行')
            before_text=p.locator('#dialog .liveProgress').inner_text()
            assert '%' not in before_text and 'RAW_STDERR_SECRET_UI_999' not in before_text, before_text
            if live_shot_dir:
                p.screenshot(path=str(Path(live_shot_dir)/'live-before-output.png'))
            send_sig('UI_PHASED.emit')
            wait_sig('UI_PHASED.emitted')
            expect(p.locator('#dialog .liveProgress')).to_contain_text('最近有输出',timeout=5000)
            expect(p.locator('#dialog .liveProgress')).to_contain_text('次输出活动',timeout=5000)
            after_text=p.locator('#dialog').inner_text()
            assert 'RAW_STDERR_SECRET_UI_999' not in after_text, after_text
            if live_shot_dir:
                p.screenshot(path=str(Path(live_shot_dir)/'live-after-output.png'))
            send_sig('UI_PHASED.finish')
            expect(p.locator('#dialog')).to_contain_text('已完成',timeout=5000)
            expect(p.locator('#dialog')).to_contain_text('ui-phased-done',timeout=5000)
            assert p.locator('#dialog .liveProgress').count()==0
            assert '执行中' not in p.locator('#dialog').inner_text()
            if live_shot_dir:
                p.screenshot(path=str(Path(live_shot_dir)/'live-completed.png'))
            click('close','#dialog')
            # 2. Quiet task: remains calm without fake output, then completes
            start_local_claude_task('安静任务验收','UI_QUIET')
            wait_sig('UI_QUIET.started')
            expect(p.locator('#dialog .liveProgress')).to_contain_text('尚未收到输出',timeout=5000)
            p.wait_for_timeout(1200)
            expect(p.locator('#dialog .liveProgress')).to_contain_text('尚未收到输出')
            expect(p.locator('#dialog .liveProgress')).to_contain_text('无输出不代表卡死')
            send_sig('UI_QUIET.finish')
            expect(p.locator('#dialog')).to_contain_text('已完成',timeout=5000)
            expect(p.locator('#dialog')).to_contain_text('ui-quiet-done',timeout=5000)
            assert p.locator('#dialog .liveProgress').count()==0
            click('close','#dialog')
            # 3. Two-task isolation + same-run disclosure scoping + switching detail modals + page reload
            start_local_claude_task('隔离任务A','UI_ISO_A')
            wait_sig('UI_ISO_A.started')
            click('close','#dialog')
            start_local_claude_task('隔离任务B','UI_ISO_B')
            wait_sig('UI_ISO_B.started')
            click('close','#dialog')
            send_sig('UI_ISO_A.emit')
            wait_sig('UI_ISO_A.emitted')
            p.locator('.runRow',has_text='隔离任务A').first.click()
            expect(p.locator('#dialog .liveProgress')).to_contain_text('最近有输出',timeout=5000)
            # Expand 原始指令 on task A/s1 -> stays open across same-run live refresh
            p.locator('#dialog details[data-step-details="s1"] summary').click()
            assert p.locator('#dialog details[data-step-details="s1"]').evaluate('el => el.open') is True
            p.wait_for_timeout(1200)
            assert p.locator('#dialog details[data-step-details="s1"]').evaluate('el => el.open') is True
            click('close','#dialog')
            # Opening task B/s1 must NOT inherit task A's expanded 原始指令 disclosure
            p.locator('.runRow',has_text='隔离任务B').first.click()
            expect(p.locator('#dialog .liveProgress')).to_contain_text('尚未收到输出',timeout=5000)
            assert p.locator('#dialog details[data-step-details="s1"]').evaluate('el => el.open') is False
            click('close','#dialog')
            p.reload();p.locator('#prompt').wait_for();go('runs')
            p.locator('.runRow',has_text='隔离任务A').first.click()
            expect(p.locator('#dialog .liveProgress')).to_contain_text('最近有输出',timeout=5000)
            click('close','#dialog')
            p.locator('.runRow',has_text='隔离任务B').first.click()
            expect(p.locator('#dialog .liveProgress')).to_contain_text('尚未收到输出',timeout=5000)
            click('close','#dialog')
            send_sig('UI_ISO_A.finish');send_sig('UI_ISO_B.finish')
            expect(p.locator('.runRow',has_text='隔离任务A').first).to_contain_text('已完成',timeout=5000)
            expect(p.locator('.runRow',has_text='隔离任务B').first).to_contain_text('已完成',timeout=5000)
            # 4. Cancellation clears live progress and removes running state
            start_local_claude_task('取消进度验收','UI_CANCEL')
            wait_sig('UI_CANCEL.started')
            expect(p.locator('#dialog .liveProgress')).to_contain_text('尚未收到输出',timeout=5000)
            click('cancel','#dialog');click('confirm','#dialog')
            expect(p.locator('.runRow',has_text='取消进度验收').first).to_contain_text('已取消',timeout=5000)
            p.locator('.runRow',has_text='取消进度验收').first.click()
            expect(p.locator('#dialog')).to_contain_text('已取消',timeout=5000)
            assert p.locator('#dialog .liveProgress').count()==0
            assert '执行中' not in p.locator('#dialog').inner_text()
            if live_shot_dir:
                p.screenshot(path=str(Path(live_shot_dir)/'live-cancelled.png'))
            click('close','#dialog')
            # Moved local project relink regression: temporary fake dirs, active-work blocking,
            # invalid path, cancellation, permission reset, reloaded persistence, and old alias reuse.
            orig_dir=Path(tmp).parent/('relink-old-'+Path(tmp).name)
            moved_dir=Path(tmp).parent/('relink-new-'+Path(tmp).name)
            orig_dir.mkdir();moved_dir.mkdir()
            (orig_dir/'old-marker.txt').write_text('keep-old')
            (moved_dir/'new-marker.txt').write_text('keep-new')
            orig_real=str(orig_dir.resolve())
            moved_real=str(moved_dir.resolve())
            go('hosts');click('addProject')
            p.locator('[name=ProjectName]').fill('relink-work')
            p.locator('[name=Path]').fill(orig_real)
            p.locator('#dialog [name=Edit]').check()
            click('saveProject')
            relink_row=p.locator('.projectList .agentRow[data-project="relink-work"]')
            expect(relink_row).to_contain_text(orig_real)
            expect(relink_row).to_contain_text('允许编辑')
            # Save a workflow template (edit mode) and run a history item referencing the old alias
            go('build');click('reset')
            p.locator('#jobTitle').fill('relink-tpl')
            p.locator('[name=Node]').select_option('local')
            p.locator('[name=Agent]').select_option('claude')
            p.locator('[name=Project]').select_option('relink-work')
            p.locator('[name=Mode]').select_option('edit')
            p.locator('[name=Prompt]').fill('检查 relink-work 变更')
            click('saveTemplate')
            expect(p.locator('#toast')).to_have_text('已保存为模板')
            # Run a plan-mode history job on relink-work so run history references relink-work
            p.locator('#jobTitle').fill('relink-history')
            p.locator('[name=Mode]').select_option('plan')
            click('review')
            expect(p.locator('#dialog')).to_contain_text('relink-work')
            expect(p.locator('#dialog')).to_contain_text(orig_real)
            click('confirm')
            expect(p.locator('#dialog')).to_contain_text('已完成',timeout=6500)
            click('close')
            # Start an approved queued loop referencing relink-work to verify active-work blocking
            go('build');click('reset')
            p.locator('#jobTitle').fill('relink-active-loop')
            p.locator('[name=Node]').select_option('local')
            p.locator('[name=Agent]').select_option('claude')
            p.locator('[name=Project]').select_option('relink-work')
            p.locator('[name=Mode]').select_option('plan')
            p.locator('[name=Prompt]').fill('循环检查 relink-work')
            p.locator('#loopYes').check()
            click('review');click('confirm')
            expect(p.locator('.cycle').first).to_contain_text('1 / 2',timeout=6000)
            # Active-work blocking: relink must be rejected without mutating anything
            go('hosts')
            relink_row.locator('[data-act="relinkProject"]').click()
            p.locator('#dialog [name=Path]').fill(moved_real)
            click('reviewRelink')
            expect(p.locator('#dialog .alertNote')).to_contain_text('正在运行或已排队待执行的任务')
            click('close')
            expect(relink_row).to_contain_text(orig_real)
            expect(relink_row).to_contain_text('允许编辑')
            # Stop the queued loop so relink can proceed
            go('runs')
            p.locator('.cycle [data-act="stopLoop"]').first.click();click('confirm')
            expect(p.locator('.cycle').first).to_contain_text('已取消',timeout=5000)
            # Invalid path rejection
            go('hosts')
            relink_row.locator('[data-act="relinkProject"]').click()
            expect(p.locator('#dialog [name=OldPath]')).to_have_value(orig_real)
            expect(p.locator('#dialog [name=Edit]')).not_to_be_checked()
            if os.environ.get('FLEET_SCREENSHOT_DIR'):
                p.locator('#dialog [name=Path]').fill(moved_real)
                p.screenshot(path=str(Path(os.environ['FLEET_SCREENSHOT_DIR'])/'relink-modal.png'))
            p.locator('#dialog [name=Path]').fill(str(Path(tmp).parent/('missing-relink-'+Path(tmp).name)))
            click('reviewRelink')
            expect(p.locator('#dialog .alertNote')).to_contain_text('无法定位该目录')
            # Cancellation at confirmation step leaves project unchanged
            p.locator('#dialog [name=Path]').fill(moved_real)
            expect(p.locator('#dialog [name=Edit]')).not_to_be_checked()
            click('reviewRelink')
            expect(p.locator('#dialog')).to_contain_text('确认重新关联 · relink-work')
            expect(p.locator('#dialog')).to_contain_text('原目录：'+orig_real)
            expect(p.locator('#dialog')).to_contain_text('新目录：'+moved_real)
            expect(p.locator('#dialog')).to_contain_text('分析模式（只读）')
            expect(p.locator('#dialog')).to_contain_text('已重置原目录编辑权限')
            if os.environ.get('FLEET_SCREENSHOT_DIR'):
                p.screenshot(path=str(Path(os.environ['FLEET_SCREENSHOT_DIR'])/'relink-confirm.png'))
            click('close')
            expect(relink_row).to_contain_text(orig_real)
            expect(relink_row).to_contain_text('允许编辑')
            # Deliberate relink with default read-only permission reset
            relink_row.locator('[data-act="relinkProject"]').click()
            p.locator('#dialog [name=Path]').fill(moved_real)
            expect(p.locator('#dialog [name=Edit]')).not_to_be_checked()
            click('reviewRelink')
            click('confirm')
            expect(p.locator('#toast')).to_contain_text('项目目录已重新关联')
            expect(relink_row).to_contain_text(moved_real)
            expect(relink_row).to_contain_text('分析模式')
            expect(p.locator('.hosts')).to_contain_text('relink-work（只读）')
            expect(p.locator('.hosts')).to_contain_text('desk（只读）')
            expect(p.locator('.hosts')).to_contain_text('editable-app（可编辑）')
            if os.environ.get('FLEET_SCREENSHOT_DIR'):
                p.screenshot(path=str(Path(os.environ['FLEET_SCREENSHOT_DIR'])/'hosts-relinked.png'))
            # Neither folder was deleted, renamed, copied, or touched
            assert (orig_dir/'old-marker.txt').read_text()=='keep-old'
            assert (moved_dir/'new-marker.txt').read_text()=='keep-new'
            assert not (moved_dir/'old-marker.txt').exists()
            assert not (orig_dir/'new-marker.txt').exists()
            # Reloaded persistence (page reload + full process restart)
            p.reload();p.locator('#prompt').wait_for();go('hosts')
            expect(relink_row).to_contain_text(moved_real)
            expect(relink_row).to_contain_text('分析模式')
            stop();boot();go('hosts')
            relink_row=p.locator('.projectList .agentRow[data-project="relink-work"]')
            expect(relink_row).to_contain_text(moved_real)
            expect(relink_row).to_contain_text('分析模式')
            # Old alias reuse via saved template: resets edit mode to plan and still requires final user review
            go('build');click('templates')
            p.locator('#dialog [data-act="useTemplate"]',has_text='relink-tpl').click()
            expect(p.locator('[name=Project]')).to_have_value('relink-work')
            expect(p.locator('[name=Project] option[value="relink-work"]')).to_have_text('relink-work · 只读')
            expect(p.locator('[name=Mode]')).to_have_value('plan')
            expect(p.locator('[name=Mode] option[value="edit"]')).to_have_count(0)
            click('review')
            expect(p.locator('#dialog')).to_contain_text('确认派发 · relink-tpl')
            expect(p.locator('#dialog')).to_contain_text(moved_real)
            click('close')
            # Old alias reuse via run history: still refers to relink-work and executes after final user review
            go('runs')
            p.locator('#runRows .runRow',has_text='relink-history').first.click()
            click('reuse')
            expect(p.locator('[name=Project]')).to_have_value('relink-work')
            click('review')
            expect(p.locator('#dialog')).to_contain_text(moved_real)
            click('confirm')
            expect(p.locator('#dialog')).to_contain_text('已完成',timeout=6500)
            click('close')
            # Two-window concurrent relink regression: window 1 previews moved->B, window 2 previews moved->C,
            # window 2 confirms C, then window 1's stale confirmation (B) is rejected without overwriting C.
            stale_b_dir=Path(tmp).parent/('relink-b-'+Path(tmp).name)
            fresh_c_dir=Path(tmp).parent/('relink-c-'+Path(tmp).name)
            stale_b_dir.mkdir();fresh_c_dir.mkdir()
            stale_b_real=str(stale_b_dir.resolve())
            fresh_c_real=str(fresh_c_dir.resolve())
            go('hosts')
            p2=browser.new_page(viewport={'width':1320,'height':820})
            p2.set_default_timeout(4000)
            p2.on('pageerror',lambda e:errors.append(str(e)))
            try:
                p2.goto(current_url)
                p2.locator('#prompt').wait_for()
                p2.locator('#side .nav[data-arg="hosts"]').click()
                relink_row2=p2.locator('.projectList .agentRow[data-project="relink-work"]')
                expect(relink_row2).to_contain_text(moved_real)
                # Window 1 opens relink preview moved -> B
                relink_row.locator('[data-act="relinkProject"]').click()
                p.locator('#dialog [name=Path]').fill(stale_b_real)
                click('reviewRelink')
                expect(p.locator('#dialog')).to_contain_text('新目录：'+stale_b_real)
                # Window 2 opens relink preview moved -> C and confirms C
                relink_row2.locator('[data-act="relinkProject"]').click()
                p2.locator('#dialog [name=Path]').fill(fresh_c_real)
                p2.locator('[data-act="reviewRelink"]').first.click()
                expect(p2.locator('#dialog')).to_contain_text('新目录：'+fresh_c_real)
                p2.locator('[data-act="confirm"]').first.click()
                expect(p2.locator('#toast')).to_contain_text('项目目录已重新关联')
                expect(relink_row2).to_contain_text(fresh_c_real)
                # Window 1 now confirms its stale preview (B): must be rejected and refresh to C
                click('confirm')
                expect(p.locator('#toast')).to_contain_text('重新预览')
                expect(relink_row).to_contain_text(fresh_c_real)
                assert stale_b_real not in relink_row.inner_text()
            finally:
                p2.close()
            go('hosts');relink_row.locator('[data-act="dropProject"]').click();click('confirm')
            expect(relink_row).to_have_count(0)
            (orig_dir/'old-marker.txt').unlink();orig_dir.rmdir()
            (moved_dir/'new-marker.txt').unlink();moved_dir.rmdir()
            stale_b_dir.rmdir();fresh_c_dir.rmdir()
            # End-to-end chat proposal draft import: Project/Model/Timeout/After/Include preservation,
            # read-only enforcement, cancel-without-execution, confirm-with-exact-fields,
            # invalid draft rejections, and legacy draft compatibility.
            draft_proj_dir=Path(tmp).parent/('draft-proj-'+Path(tmp).name)
            draft_proj_dir.mkdir()
            draft_proj_real=str(draft_proj_dir.resolve())
            go('hosts');click('addProject')
            p.locator('[name=ProjectName]').fill('draft-proj')
            p.locator('[name=Path]').fill(draft_proj_real)
            # Mark project editable to verify chat drafts STILL stay read-only and reject edit requests
            p.locator('#dialog [name=Edit]').check()
            click('saveProject')
            expect(p.locator('.projectList')).to_contain_text('draft-proj')
            # Enable ShareStatus so chat receives schema guidance without leaking local project list upstream
            go('settings')
            p.locator('[name=ShareStatus]').check()
            click('saveSettings')
            expect(p.locator('#toast')).to_contain_text('偏好设置已保存')
            go('runs')
            runs_before_draft=p.locator('#runRows .runRow').count()
            trace_before_draft=len(claude_trace.read_text(encoding='utf-8').splitlines()) if claude_trace.exists() else 0
            # 1. Valid multi-step proposal with explicit Project, Model, Timeout, After, Include
            go('chat')
            calls_before_proposal=len(calls)
            chat('PROPOSAL_MULTI_VALID 请在 draft-proj 用 claude-sonnet-4-5 检查，120秒超时，再汇总')
            assert len(calls)==calls_before_proposal+1
            sys_prompt_sent=calls[-1]['messages'][0]['content']
            assert 'draft-proj' not in sys_prompt_sent, 'upstream system prompt leaked local project alias'
            assert draft_proj_real not in sys_prompt_sent, 'upstream system prompt leaked local project path'
            # Proposal generation must not create runs or invoke CLI
            go('runs')
            assert p.locator('#runRows .runRow').count()==runs_before_draft
            trace_now=len(claude_trace.read_text(encoding='utf-8').splitlines()) if claude_trace.exists() else 0
            assert trace_now==trace_before_draft
            # Open proposal in builder and verify all fields faithfully preserved (no silent fallback to desk/900/empty)
            go('chat')
            p.locator('[data-act="proposal"]').last.click()
            expect(p.locator('.step')).to_have_count(3)
            expect(p.locator('[data-step="0"] [name=Node]')).to_have_value('local')
            expect(p.locator('[data-step="0"] [name=Agent]')).to_have_value('claude')
            expect(p.locator('[data-step="0"] [name=Project]')).to_have_value('draft-proj')
            expect(p.locator('[data-step="0"] [name=Model]')).to_have_value('claude-sonnet-4-5')
            expect(p.locator('[data-step="0"] [name=Mode]')).to_have_value('plan')
            expect(p.locator('[data-step="0"] [name=Timeout]')).to_have_value('120')
            expect(p.locator('[data-step="1"] [name=Action]')).to_have_value('health')
            expect(p.locator('[data-step="1"] [name=Timeout]')).to_have_value('45')
            expect(p.locator('[data-step="1"] [name=dep0]')).to_have_value('after')
            expect(p.locator('[data-step="2"] [name=Project]')).to_have_value('draft-proj')
            expect(p.locator('[data-step="2"] [name=Model]')).to_have_value('claude-haiku-4-5')
            expect(p.locator('[data-step="2"] [name=Mode]')).to_have_value('plan')
            expect(p.locator('[data-step="2"] [name=Timeout]')).to_have_value('90')
            expect(p.locator('[data-step="2"] [name=dep0]')).to_have_value('include')
            expect(p.locator('[data-step="2"] [name=dep1]')).to_have_value('after')
            if os.environ.get('FLEET_SCREENSHOT_DIR'):
                Path(os.environ['FLEET_SCREENSHOT_DIR']).mkdir(parents=True,exist_ok=True)
                p.screenshot(path=str(Path(os.environ['FLEET_SCREENSHOT_DIR'])/'proposal-builder-fields.png'))
            # Review -> Cancel must NOT execute or create any run
            click('review')
            expect(p.locator('#dialog')).to_contain_text('draft-proj')
            expect(p.locator('#dialog')).to_contain_text(draft_proj_real)
            expect(p.locator('#dialog')).to_contain_text('claude-sonnet-4-5')
            expect(p.locator('#dialog')).to_contain_text('120 秒')
            expect(p.locator('#dialog')).to_contain_text('计划模式')
            expect(p.locator('#dialog')).to_contain_text('等待 s1')
            expect(p.locator('#dialog')).to_contain_text('传入 s1 的文本结果')
            if os.environ.get('FLEET_SCREENSHOT_DIR'):
                p.screenshot(path=str(Path(os.environ['FLEET_SCREENSHOT_DIR'])/'proposal-review-modal.png'))
            click('close')
            expect(p.locator('#dialog')).not_to_be_visible()
            assert (len(claude_trace.read_text(encoding='utf-8').splitlines()) if claude_trace.exists() else 0)==trace_before_draft
            go('runs')
            assert p.locator('#runRows .runRow').count()==runs_before_draft
            # Return to build tab -> Review -> Confirm -> verify local CLI receives exact Project cwd, Model, plan mode, Include
            go('build')
            click('review');click('confirm')
            expect(p.locator('#dialog')).to_contain_text('已完成',timeout=6500)
            click('close')
            trace_lines=[json.loads(line) for line in claude_trace.read_text(encoding='utf-8').splitlines()[trace_before_draft:]]
            assert len(trace_lines)==2, trace_lines
            assert trace_lines[0]['cwd']==draft_proj_real, trace_lines[0]
            assert '--model' in trace_lines[0]['argv'] and 'claude-sonnet-4-5' in trace_lines[0]['argv'], trace_lines[0]['argv']
            assert 'plan' in trace_lines[0]['argv'] and 'acceptEdits' not in trace_lines[0]['argv'], trace_lines[0]['argv']
            assert trace_lines[1]['cwd']==draft_proj_real, trace_lines[1]
            assert '--model' in trace_lines[1]['argv'] and 'claude-haiku-4-5' in trace_lines[1]['argv'], trace_lines[1]['argv']
            assert 'plan' in trace_lines[1]['argv'] and 'acceptEdits' not in trace_lines[1]['argv'], trace_lines[1]['argv']
            assert '"source": "s1"' in trace_lines[1]['prompt'] or '"source":"s1"' in trace_lines[1]['prompt'], trace_lines[1]['prompt']
            # 2. Invalid proposals must be rejected with clear errors (no silent fallback to desk, no edit grant, no runs)
            go('runs')
            runs_after_confirm=p.locator('#runRows .runRow').count()
            assert runs_after_confirm==runs_before_draft+1
            # Seed a recognizable builder state to verify rejected proposals never overwrite it
            go('build')
            p.locator('[data-step="0"] [name=Node]').select_option('local')
            p.locator('[data-step="0"] [name=Project]').select_option('draft-proj')
            p.locator('[data-step="0"] [name=Prompt]').fill('SENTINEL_KEEP_BUILDER')
            go('chat')
            invalid_cases=[
                ('PROPOSAL_UNKNOWN_PROJ', ('nonexistent-proj',)),
                ('PROPOSAL_EDIT_MODE', ('编辑权限',)),
                ('PROPOSAL_BAD_TIMEOUT', ('超时',)),
                ('PROPOSAL_DUP_STEP', ('重复',)),
                ('PROPOSAL_FWD_DEP', ('前面的步骤',)),
                ('PROPOSAL_UNKNOWN_NODE', ('ghost-node',)),
                ('PROPOSAL_VERSION_PROJ', ('version', '节点级操作', 'draft-proj')),
                ('PROPOSAL_HEALTH_PROJ', ('health', '节点级操作', 'draft-proj')),
            ]
            trace_before_invalid=len(claude_trace.read_text(encoding='utf-8').splitlines()) if claude_trace.exists() else 0
            for trigger, expected_errs in invalid_cases:
                chat(trigger)
                p.locator('[data-act="proposal"]').last.click()
                for expected_err in expected_errs:
                    expect(p.locator('#toast')).to_contain_text(expected_err)
                # Must remain on chat tab (never imported into builder or silently reset to desk)
                expect(p.locator('#prompt')).to_be_visible()
            assert (len(claude_trace.read_text(encoding='utf-8').splitlines()) if claude_trace.exists() else 0)==trace_before_invalid
            # Verify existing builder state was not overwritten with desk and 0 new runs were created
            go('build')
            expect(p.locator('.step')).to_have_count(1)
            expect(p.locator('[data-step="0"] [name=Action]')).to_have_value('ask')
            expect(p.locator('[data-step="0"] [name=Project]')).to_have_value('draft-proj')
            expect(p.locator('[data-step="0"] [name=Prompt]')).to_have_value('SENTINEL_KEEP_BUILDER')
            go('runs')
            assert p.locator('#runRows .runRow').count()==runs_after_confirm
            go('chat')
            # 2b. Valid node-scoped version (Project omitted) + health (explicit default desk) import cleanly without executing
            chat('PROPOSAL_NODE_SCOPED_VALID')
            p.locator('[data-act="proposal"]').last.click()
            expect(p.locator('.step')).to_have_count(2)
            expect(p.locator('[data-step="0"] [name=Action]')).to_have_value('version')
            expect(p.locator('[data-step="0"] [name=Agent]')).to_have_value('claude')
            expect(p.locator('[data-step="0"] [name=Timeout]')).to_have_value('35')
            expect(p.locator('[data-step="1"] [name=Action]')).to_have_value('health')
            expect(p.locator('[data-step="1"] [name=Timeout]')).to_have_value('25')
            expect(p.locator('[data-step="1"] [name=dep0]')).to_have_value('after')
            click('review')
            expect(p.locator('#dialog')).to_contain_text('CLI 版本 · 35 秒')
            expect(p.locator('#dialog')).to_contain_text('节点状态 · 25 秒')
            click('close')
            expect(p.locator('#dialog')).not_to_be_visible()
            go('chat')
            # 3. Legacy minimal proposal (no Project/Model/Timeout/Mode) still works with defaults
            chat('PROPOSAL_LEGACY_MIN')
            p.locator('[data-act="proposal"]').last.click()
            expect(p.locator('.step')).to_have_count(1)
            expect(p.locator('[data-step="0"] [name=Project]')).to_have_value('desk')
            expect(p.locator('[data-step="0"] [name=Model]')).to_have_value('')
            expect(p.locator('[data-step="0"] [name=Mode]')).to_have_value('plan')
            expect(p.locator('[data-step="0"] [name=Timeout]')).to_have_value('900')
            go('runs')
            assert p.locator('#runRows .runRow').count()==runs_after_confirm
            go('hosts')
            p.locator('.projectList .agentRow[data-project="draft-proj"] [data-act="dropProject"]').click()
            click('confirm')
            expect(p.locator('.projectList .agentRow[data-project="draft-proj"]')).to_have_count(0)
            draft_proj_dir.rmdir()
            # Safe Retry From Failed Step (Phase 1: local read-only multi-step workflow)
            retry_proj_dir=Path(tempfile.mkdtemp(prefix='fleet-retry-ro-'))
            retry_proj_real=str(retry_proj_dir.resolve())
            go('hosts')
            click('addProject')
            p.locator('#dialog [name=ProjectName]').fill('retry-ro')
            p.locator('#dialog [name=Path]').fill(str(retry_proj_dir))
            click('saveProject')
            expect(p.locator('.projectList .agentRow[data-project="retry-ro"]')).to_be_visible()
            go('runs')
            runs_before_retry_wf=p.locator('#runRows .runRow').count()
            trace_before_retry_wf=len(claude_trace.read_text(encoding='utf-8').splitlines()) if claude_trace.exists() else 0
            go('build')
            click('reset')
            p.locator('#jobTitle').fill('三步只读重试验收')
            p.locator('[data-step="0"] [name=Node]').select_option('local')
            p.locator('[data-step="0"] [name=Action]').select_option('ask')
            p.locator('[data-step="0"] [name=Agent]').select_option('claude')
            p.locator('[data-step="0"] [name=Project]').select_option('retry-ro')
            p.locator('[data-step="0"] [name=Model]').fill('claude-sonnet-4-5')
            p.locator('[data-step="0"] [name=Timeout]').fill('120')
            p.locator('[data-step="0"] [name=Prompt]').fill('RETRY_UI_A 检查模块A')
            click('addStep')
            p.locator('[data-step="1"] [name=Node]').select_option('local')
            p.locator('[data-step="1"] [name=Action]').select_option('ask')
            p.locator('[data-step="1"] [name=Agent]').select_option('claude')
            p.locator('[data-step="1"] [name=Project]').select_option('retry-ro')
            p.locator('[data-step="1"] [name=Model]').fill('claude-sonnet-4-5')
            p.locator('[data-step="1"] [name=Timeout]').fill('180')
            p.locator('[data-step="1"] [name=dep0]').select_option('after')
            p.locator('[data-step="1"] [name=Prompt]').fill('RETRY_UI_B 检查模块B')
            click('addStep')
            p.locator('[data-step="2"] [name=Node]').select_option('local')
            p.locator('[data-step="2"] [name=Action]').select_option('ask')
            p.locator('[data-step="2"] [name=Agent]').select_option('claude')
            p.locator('[data-step="2"] [name=Project]').select_option('retry-ro')
            p.locator('[data-step="2"] [name=Model]').fill('claude-haiku-4-5')
            p.locator('[data-step="2"] [name=Timeout]').fill('90')
            p.locator('[data-step="2"] [name=dep0]').select_option('include')
            p.locator('[data-step="2"] [name=dep1]').select_option('include')
            p.locator('[data-step="2"] [name=Prompt]').fill('RETRY_UI_C 汇总A与B')
            click('review')
            click('confirm')
            expect(p.locator('#dialog')).to_contain_text('失败',timeout=12000)
            expect(p.locator('#dialog [data-step-row="s1"]')).to_contain_text('已完成')
            expect(p.locator('#dialog [data-step-row="s2"]')).to_contain_text('失败')
            expect(p.locator('#dialog [data-step-row="s3"]')).to_contain_text('受阻')
            orig_retry_run_id=p.locator('#dialog').get_attribute('data-run')
            assert orig_retry_run_id
            # Preview retry and CANCEL -> zero new runs, zero new CLI calls
            expect(p.locator('#dialog [data-act="retryPreview"]')).to_be_visible()
            p.locator('#dialog [data-act="retryPreview"]').click()
            expect(p.locator('#dialog [data-retry-preview]')).to_be_visible()
            expect(p.locator('#dialog [data-retry-step="s1"][data-retry-decision="reuse"]')).to_contain_text('复用已有收据')
            expect(p.locator('#dialog [data-retry-step="s1"]')).to_contain_text(orig_retry_run_id[:8])
            expect(p.locator('#dialog [data-retry-step="s2"][data-retry-decision="rerun"]')).to_contain_text('重新执行')
            expect(p.locator('#dialog [data-retry-step="s2"]')).to_contain_text('claude-sonnet-4-5')
            expect(p.locator('#dialog [data-retry-step="s2"]')).to_contain_text('180 秒')
            expect(p.locator('#dialog [data-retry-step="s2"]')).to_contain_text(retry_proj_real)
            expect(p.locator('#dialog [data-retry-step="s3"][data-retry-decision="rerun"]')).to_contain_text('重新执行')
            expect(p.locator('#dialog [data-retry-step="s3"]')).to_contain_text('claude-haiku-4-5')
            expect(p.locator('#dialog [data-retry-step="s3"]')).to_contain_text('传入 s1、s2 的结果')
            shot_dir=os.environ.get('FLEET_RETRY_SCREENSHOT_DIR')
            if shot_dir:
                p.set_viewport_size(dict(width=1280,height=840))
                p.screenshot(path=str(Path(shot_dir)/'retry-preview.png'))
            trace_after_orig=len(claude_trace.read_text(encoding='utf-8').splitlines())
            assert trace_after_orig==trace_before_retry_wf+2
            p.locator('#dialog footer [data-act="close"]').click()
            expect(p.locator('#dialog')).not_to_be_visible()
            assert p.locator('#runRows .runRow').count()==runs_before_retry_wf+1
            assert len(claude_trace.read_text(encoding='utf-8').splitlines())==trace_after_orig
            # Open original run again, preview and CONFIRM retry
            p.locator(f'#runRows .runRow[data-arg="{orig_retry_run_id}"]').click()
            p.locator('#dialog [data-act="retryPreview"]').click()
            expect(p.locator('#dialog [data-retry-preview]')).to_be_visible()
            p.locator('#dialog footer [data-act="confirm"]').click()
            expect(p.locator('#dialog')).to_contain_text('已完成',timeout=12000)
            expect(p.locator('#dialog [data-step-row="s1"]')).to_contain_text('已复用原运行')
            expect(p.locator('#dialog [data-step-row="s1"]')).to_contain_text('RETRY_UI_RECEIPT_A_OK')
            expect(p.locator('#dialog [data-step-row="s2"]')).to_contain_text('RETRY_UI_RECEIPT_B_OK')
            expect(p.locator('#dialog [data-step-row="s3"]')).to_contain_text('RETRY_UI_RECEIPT_C_OK')
            expect(p.locator('#dialog [data-retry-of]')).to_contain_text(orig_retry_run_id[:8])
            new_retry_run_id=p.locator('#dialog').get_attribute('data-run')
            assert new_retry_run_id and new_retry_run_id!=orig_retry_run_id
            if shot_dir:
                p.screenshot(path=str(Path(shot_dir)/'retry-completed.png'))
            # Verify CLI invocation counts: A=1, B=2, C=1 and C received A+B receipts with read-only & model preserved
            retry_trace=[json.loads(line) for line in claude_trace.read_text(encoding='utf-8').splitlines()[trace_before_retry_wf:]]
            assert len(retry_trace)==4, retry_trace
            a_calls=[c for c in retry_trace if c['prompt'].startswith('RETRY_UI_A')]
            b_calls=[c for c in retry_trace if c['prompt'].startswith('RETRY_UI_B')]
            c_calls=[c for c in retry_trace if c['prompt'].startswith('RETRY_UI_C')]
            assert len(a_calls)==1 and len(b_calls)==2 and len(c_calls)==1, (len(a_calls),len(b_calls),len(c_calls))
            assert 'RETRY_UI_RECEIPT_A_OK' in c_calls[0]['prompt'] and 'RETRY_UI_RECEIPT_B_OK' in c_calls[0]['prompt'], c_calls[0]['prompt']
            assert b_calls[1]['cwd']==retry_proj_real and c_calls[0]['cwd']==retry_proj_real
            assert 'plan' in b_calls[1]['argv'] and 'acceptEdits' not in b_calls[1]['argv']
            assert '--model' in b_calls[1]['argv'] and 'claude-sonnet-4-5' in b_calls[1]['argv']
            assert '--model' in c_calls[0]['argv'] and 'claude-haiku-4-5' in c_calls[0]['argv']
            # Jump back to original run via provenance link -> original run immutable
            p.locator('#dialog [data-retry-of] [data-act="detail"]').click()
            expect(p.locator('#dialog')).to_contain_text('失败')
            expect(p.locator('#dialog [data-step-row="s2"]')).to_contain_text('失败')
            expect(p.locator('#dialog [data-step-row="s3"]')).to_contain_text('受阻')
            # Ordinary reuse still opens builder with all 3 steps without auto-running
            p.locator('#dialog footer [data-act="reuse"]').click()
            expect(p.locator('.step')).to_have_count(3)
            # Delayed real /api/previewRetry race tests (never fake responses):
            def install_preview_gate():
                p.evaluate("""() => {
                    window.__origPreviewFetch = window.fetch.bind(window)
                    window.__slowPreviewReady = false
                    window.__slowPreviewConsumed = false
                    window.__releaseSlowPreview = null
                    window.fetch = async (url, opts) => {
                        if (url === '/api/previewRetry') {
                            const resp = await window.__origPreviewFetch(url, opts)
                            await new Promise((resolve) => {
                                window.__slowPreviewReady = true
                                window.__releaseSlowPreview = resolve
                            })
                            const origJson = resp.json.bind(resp)
                            resp.json = async () => {
                                try {
                                    return await origJson()
                                } finally {
                                    window.__slowPreviewConsumed = true
                                }
                            }
                            return resp
                        }
                        return window.__origPreviewFetch(url, opts)
                    }
                }""")
            def release_preview_gate():
                p.evaluate("""() => {
                    if (window.__releaseSlowPreview) window.__releaseSlowPreview()
                    if (window.__origPreviewFetch) window.fetch = window.__origPreviewFetch
                }""")
                p.wait_for_function('() => window.__slowPreviewConsumed === true', timeout=3000)
                p.evaluate('() => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)))')
            # 1) Delayed 200 /api/previewRetry: close detail + switch to Settings before release -> must NOT pop over Settings
            go('runs')
            p.locator(f'#runRows .runRow[data-arg="{orig_retry_run_id}"]').click()
            expect(p.locator('#dialog [data-act="retryPreview"]')).to_be_visible()
            install_preview_gate()
            p.locator('#dialog [data-act="retryPreview"]').click()
            p.wait_for_function('() => window.__slowPreviewReady === true', timeout=3000)
            p.locator('#dialog [data-act="close"]').first.click()
            expect(p.locator('#dialog')).not_to_be_visible()
            go('settings')
            expect(p.locator('#config')).to_be_visible()
            release_preview_gate()
            expect(p.locator('#dialog')).not_to_be_visible()
            expect(p.locator('#config')).to_be_visible()
            # 2) Delayed 200 /api/previewRetry: close and open another run's detail -> late response must NOT hijack new detail
            go('runs')
            p.locator(f'#runRows .runRow[data-arg="{orig_retry_run_id}"]').click()
            install_preview_gate()
            p.locator('#dialog [data-act="retryPreview"]').click()
            p.wait_for_function('() => window.__slowPreviewReady === true', timeout=3000)
            p.locator('#dialog [data-act="close"]').first.click()
            p.locator(f'#runRows .runRow[data-arg="{new_retry_run_id}"]').click()
            expect(p.locator('#dialog')).to_have_attribute('data-run', new_retry_run_id)
            release_preview_gate()
            expect(p.locator('#dialog')).to_be_visible()
            expect(p.locator('#dialog')).to_have_attribute('data-run', new_retry_run_id)
            assert p.locator('#dialog [data-retry-preview]').count()==0
            click('close','#dialog')
            # 3) Background tick() auto-refresh while another task is live MUST NOT invalidate a valid in-flight previewRetry
            for sig_name in ('UI_QUIET.started', 'UI_QUIET.finish'):
                (sig_dir/sig_name).unlink(missing_ok=True)
            start_local_claude_task('后台运行不干扰预览','UI_QUIET')
            wait_sig('UI_QUIET.started')
            click('close','#dialog')
            go('runs')
            p.locator(f'#runRows .runRow[data-arg="{orig_retry_run_id}"]').click()
            install_preview_gate()
            p.locator('#dialog [data-act="retryPreview"]').click()
            p.wait_for_function('() => window.__slowPreviewReady === true', timeout=3000)
            # Let at least one 1s tick() auto-refresh cycle execute while previewRetry is in flight
            p.wait_for_timeout(1300)
            release_preview_gate()
            expect(p.locator('#dialog [data-retry-preview]')).to_be_visible()
            p.locator('#dialog footer [data-act="close"]').click()
            expect(p.locator('#dialog')).not_to_be_visible()
            send_sig('UI_QUIET.finish')
            expect(p.locator('.runRow',has_text='后台运行不干扰预览').first).to_contain_text('已完成',timeout=6000)
            # 4) Delayed 400 error /api/previewRetry: drop project via API while detail is open, hold real 400,
            # press Escape + switch to Settings -> late error must NOT pop refusal modal over Settings
            p.locator(f'#runRows .runRow[data-arg="{orig_retry_run_id}"]').click()
            expect(p.locator('#dialog [data-act="retryPreview"]')).to_be_visible()
            p.evaluate("""async () => {
                const r = await fetch('/api/project', {
                    method: 'POST',
                    headers: {'Content-Type': 'application/json', 'X-Fleet': sessionStorage.fleet},
                    body: JSON.stringify({Project: {Name: 'retry-ro'}, Remove: true})
                })
                if (!r.ok) throw new Error('drop project failed')
            }""")
            install_preview_gate()
            p.locator('#dialog [data-act="retryPreview"]').click()
            p.wait_for_function('() => window.__slowPreviewReady === true', timeout=3000)
            p.keyboard.press('Escape')
            expect(p.locator('#dialog')).not_to_be_visible()
            go('settings')
            expect(p.locator('#config')).to_be_visible()
            release_preview_gate()
            expect(p.locator('#dialog')).not_to_be_visible()
            expect(p.locator('#config')).to_be_visible()
            # Refresh state -> removed project now explicitly shows ineligible notice in detail (no fallback to desk)
            p.reload();p.locator('#prompt').wait_for()
            go('runs')
            p.locator(f'#runRows .runRow[data-arg="{orig_retry_run_id}"]').click()
            expect(p.locator('#dialog [data-retry-ineligible="1"]')).to_contain_text('已移除或未授权')
            expect(p.locator('#dialog [data-act="retryPreview"]')).to_have_count(0)
            click('close')
            # Restart persistence: both original and retry runs remain viewable after reboot
            stop()
            boot()
            go('runs')
            expect(p.locator(f'#runRows .runRow[data-arg="{orig_retry_run_id}"]')).to_be_visible()
            expect(p.locator(f'#runRows .runRow[data-arg="{new_retry_run_id}"]')).to_be_visible()
            p.locator(f'#runRows .runRow[data-arg="{new_retry_run_id}"]').click()
            expect(p.locator('#dialog [data-retry-of]')).to_contain_text(orig_retry_run_id[:8])
            expect(p.locator('#dialog [data-step-row="s1"]')).to_contain_text('已复用原运行')
            click('close')
            retry_proj_dir.rmdir()
            for w,h in [(840,580),(1280,780),(1920,1080)]:
                p.set_viewport_size(dict(width=w,height=h))
                for tab in ['chat','hosts','settings','memory','build','runs']:
                    go(tab)
                    assert p.locator('#view').evaluate('v=>v.scrollWidth<=v.clientWidth+1'),(w,tab)
            assert not errors,errors
            stop()
            # 1200-message synthetic desktop history search, pagination, bounded context window,
            # out-of-order response guard, deleted target handling, draft preservation, and restart.
            calls_before_history_scale=len(calls)
            run_history_scale_checks(browser, bin_dir, os.environ.get('FLEET_DEV','/tmp/fleet-dev'), os.environ.get('FLEET_HISTORY_SCREENSHOT_DIR',''))
            assert len(calls)==calls_before_history_scale,'local history search/pagination must never call external model'
            print('PASS · 2 boots, decoupled API/SSH settings + failures + refresh + restart + disconnect, memory + draft persistence, local commands, streaming, recall, history, 1200-msg bounded history pagination/windowing, output filtering, templates, two-step workflow, results, export, theme, 3 sizes, project scopes, agent shortcut, loop stop, diagnostics')
        except Exception:
            if p is not None and not p.is_closed():
                print(errors,p.locator('body').inner_text()[-800:])
                p.screenshot(path=os.environ.get('FLEET_FAILURE_SCREENSHOT','/tmp/failure.png'))
            raise
        finally:
            stop();browser.close();server.shutdown()


def run_history_scale_checks(browser, bin_dir, fleet_dev, screenshot_dir=''):
    with tempfile.TemporaryDirectory() as htmp:
        seed_env=dict(os.environ,FLEET_SEED_DIR=htmp)
        subprocess.run(['go','test','-buildvcs=false','-run','^TestHelperSeedHistory$','.'],cwd=str(Path(__file__).resolve().parent),env=seed_env,check=True)
        env=dict(os.environ,FLEET_TEST_DIR=htmp,PATH=str(bin_dir)+':'+os.environ['PATH'])
        p=None
        proc=None
        errors=[]
        history_api_sizes=[]
        window_api_sizes=[]

        def attach_listeners(page):
            def on_response(resp):
                try:
                    if resp.url.endswith('/api/history') and resp.status==200:
                        data=resp.json()
                        history_api_sizes.append(len(data.get('items') or []))
                    elif resp.url.endswith('/api/messageWindow') and resp.status==200:
                        data=resp.json()
                        window_api_sizes.append(len(data.get('messages') or []))
                except Exception:
                    pass
            page.on('response',on_response)

        def boot_h():
            nonlocal p,proc
            proc=subprocess.Popen([fleet_dev],env=env,stdout=subprocess.PIPE,text=True)
            url=proc.stdout.readline().strip()
            p=browser.new_page(viewport={'width':1320,'height':820})
            p.set_default_timeout(5000)
            p.on('pageerror',lambda e:errors.append(str(e)))
            attach_listeners(p)
            p.goto(url)
            p.locator('#prompt').wait_for()

        def stop_h():
            nonlocal p,proc
            if p is not None and not p.is_closed():
                p.close()
            p=None
            if proc is not None and proc.poll() is None:
                proc.terminate();proc.wait(5)
            proc=None

        try:
            boot_h()
            # 1. Initial latest view is bounded to 120 DOM messages and exposes older navigation.
            assert p.locator('#stream .msg, #stream .event').count()==120, p.locator('#stream .msg, #stream .event').count()
            expect(p.locator('#stream [data-act="olderWindow"]')).to_be_visible()
            expect(p.locator('#msg-0000000000001200')).to_be_visible()
            assert p.locator('#msg-0000000000000005').count()==0

            # Type an unsent draft that must survive search, jump, segment stepping, deleted target, and return-to-latest.
            draft_text='未发送的草稿：稍后继续讨论'
            p.locator('#prompt').fill(draft_text)
            p.wait_for_timeout(300)

            # 2. Ctrl+K opens bounded paginated search (page size 40, never all 1200).
            p.keyboard.press('Control+k')
            expect(p.locator('#dialog')).to_be_visible()
            expect(p.locator('#historyRows .historyRow')).to_have_count(40)
            assert history_api_sizes and max(history_api_sizes)<=40, history_api_sizes

            # Load 2 more pages -> 120 items total, strictly descending with zero duplicates or gaps.
            p.locator('#dialog [data-act="historyMore"]').click()
            expect(p.locator('#historyRows .historyRow')).to_have_count(80)
            p.locator('#dialog [data-act="historyMore"]').click()
            expect(p.locator('#historyRows .historyRow')).to_have_count(120)
            ids=p.locator('#historyRows .historyRow').evaluate_all('els => els.map(e => e.dataset.arg)')
            expected_ids=[f'{n:016d}' for n in range(1200,1080,-1)]
            assert ids==expected_ids, (ids[:5],ids[-5:])
            assert max(history_api_sizes)<=40, history_api_sizes

            # 3. Chinese multi-char search, English case-insensitive search, and repeated search.
            p.locator('#historySearch').fill('星舰巡检报告')
            expect(p.locator('#historyRows .historyRow')).to_have_count(40)
            while p.locator('#dialog [data-act="historyMore"]').count()>0:
                p.locator('#dialog [data-act="historyMore"]').click()
                p.wait_for_timeout(120)
            cn_ids=p.locator('#historyRows .historyRow').evaluate_all('els => els.map(e => e.dataset.arg)')
            assert len(cn_ids)==len(set(cn_ids)), 'duplicate ids in Chinese search pagination'
            assert '0000000000000005' in cn_ids and '0000000000000600' in cn_ids, cn_ids[-5:]

            p.locator('#historySearch').fill('alpha')
            expect(p.locator('#historyRows')).to_contain_text('ALPHA-LATEST-TAIL')
            p.locator('#historySearch').fill('星舰巡检报告')
            expect(p.locator('#historyRows .historyRow')).to_have_count(40)

            # 4. Out-of-order response guard: delayed query A completes after fast query B -> B remains displayed.
            p.evaluate("""() => {
                window.__origFetch = window.fetch.bind(window)
                window.__slowHistoryReady = false
                window.__releaseSlowHistory = null
                window.fetch = async (url, opts) => {
                    if (url === '/api/history' && opts && opts.body) {
                        const body = JSON.parse(opts.body)
                        if (body.Query === 'ALPHA-LATEST-TAIL') {
                            const resp = await window.__origFetch(url, opts)
                            await new Promise((resolve) => {
                                window.__slowHistoryReady = true
                                window.__releaseSlowHistory = resolve
                            })
                            return resp
                        }
                    }
                    return window.__origFetch(url, opts)
                }
            }""")
            p.locator('#historySearch').fill('ALPHA-LATEST-TAIL')
            p.wait_for_function('() => window.__slowHistoryReady === true', timeout=3000)
            p.locator('#historySearch').fill('Alpha-Early-Needle')
            expect(p.locator('#historyRows .historyRow')).to_have_count(1)
            expect(p.locator('#historyRows')).to_contain_text('第0005条早期记录')
            p.evaluate("""() => {
                if (window.__releaseSlowHistory) window.__releaseSlowHistory()
                window.fetch = window.__origFetch
            }""")
            p.wait_for_timeout(250)
            expect(p.locator('#historyRows .historyRow')).to_have_count(1)
            expect(p.locator('#historyRows')).to_contain_text('第0005条早期记录')
            assert 'ALPHA-LATEST-TAIL' not in p.locator('#historyRows').inner_text()

            if screenshot_dir:
                Path(screenshot_dir).mkdir(parents=True,exist_ok=True)
                p.locator('#historySearch').fill('星舰巡检报告')
                expect(p.locator('#historyRows .historyRow')).to_have_count(40)
                p.screenshot(path=str(Path(screenshot_dir)/'history-search-paginated.png'))

            # 5. Deleted target just before click: no wrong jump, stale row removed, draft preserved.
            p.locator('#historySearch').fill('middle-beta-check')
            expect(p.locator('#historyRows .historyRow[data-arg="0000000000000600"]')).to_have_count(1)
            p.evaluate("""async () => {
                await fetch('/api/deleteMessage', {
                    method: 'POST',
                    headers: {'Content-Type': 'application/json', 'X-Fleet': sessionStorage.fleet},
                    body: JSON.stringify({ID: '0000000000000600'})
                })
            }""")
            p.locator('#historyRows .historyRow[data-arg="0000000000000600"]').click()
            expect(p.locator('#dialog .alertNote')).to_contain_text('已不存在或已被删除')
            expect(p.locator('#historyRows .historyRow[data-arg="0000000000000600"]')).to_have_count(0)
            expect(p.locator('#prompt')).to_have_value(draft_text)

            # 5b. Real-browser delayed /api/messageWindow (around / newer / older) regressions:
            # Never fake the response; hold the real backend HTTP 200 response and wait deterministically
            # for api() to consume resp.json() + two animation frames (no fixed sleep masking).
            def install_window_gate(mode, target_id=None):
                p.evaluate("""([mode, targetId]) => {
                    window.__origWindowFetch = window.fetch.bind(window)
                    window.__slowWindowReady = false
                    window.__slowWindowConsumed = false
                    window.__releaseSlowWindow = null
                    window.fetch = async (url, opts) => {
                        if (url === '/api/messageWindow' && opts && opts.body) {
                            const body = JSON.parse(opts.body)
                            const modeOk = body.Mode === mode
                            const targetOk = !targetId || body.ID === targetId
                            if (modeOk && targetOk) {
                                const resp = await window.__origWindowFetch(url, opts)
                                await new Promise((resolve) => {
                                    window.__slowWindowReady = true
                                    window.__releaseSlowWindow = resolve
                                })
                                const origJson = resp.json.bind(resp)
                                resp.json = async () => {
                                    try {
                                        return await origJson()
                                    } finally {
                                        window.__slowWindowConsumed = true
                                    }
                                }
                                return resp
                            }
                        }
                        return window.__origWindowFetch(url, opts)
                    }
                }""", [mode, target_id])

            def release_window_gate():
                p.evaluate("""() => {
                    if (window.__releaseSlowWindow) window.__releaseSlowWindow()
                    if (window.__origWindowFetch) window.fetch = window.__origWindowFetch
                }""")
                p.wait_for_function('() => window.__slowWindowConsumed === true', timeout=3000)
                p.evaluate('() => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)))')

            # 5b-i. Click old item -> close history dialog -> switch to Settings -> release real around response:
            # Must NOT yank user from settings (.scroll) to chatView or mutate chat window.
            p.locator('#historySearch').fill('Alpha-Early-Needle')
            expect(p.locator('#historyRows .historyRow[data-arg="0000000000000005"]')).to_have_count(1)
            install_window_gate('around', '0000000000000005')
            p.locator('#historyRows .historyRow[data-arg="0000000000000005"]').click()
            p.wait_for_function('() => window.__slowWindowReady === true', timeout=3000)
            p.locator('#dialog [data-act="close"]').click()
            expect(p.locator('#dialog')).not_to_be_visible()
            p.locator('#side .nav[data-arg="settings"]').click()
            expect(p.locator('#view')).to_have_class('scroll')
            expect(p.locator('#config')).to_be_visible()
            release_window_gate()
            expect(p.locator('#view')).to_have_class('scroll')
            expect(p.locator('#config')).to_be_visible()
            p.locator('#side .nav[data-arg="chat"]').click()
            expect(p.locator('#view')).to_have_class('chatView')
            expect(p.locator('.historyBar')).to_have_count(0)
            expect(p.locator('#msg-0000000000001200')).to_be_visible()
            expect(p.locator('#prompt')).to_have_value(draft_text)

            # 5b-ii. New search inside history dialog invalidates in-flight jump:
            p.keyboard.press('Control+k')
            expect(p.locator('#dialog')).to_be_visible()
            p.locator('#historySearch').fill('ALPHA-LATEST-TAIL')
            expect(p.locator('#historyRows .historyRow[data-arg="0000000000001200"]')).to_have_count(1)
            install_window_gate('around', '0000000000001200')
            p.locator('#historyRows .historyRow[data-arg="0000000000001200"]').click()
            p.wait_for_function('() => window.__slowWindowReady === true', timeout=3000)
            p.locator('#historySearch').fill('Alpha-Early-Needle')
            expect(p.locator('#historyRows .historyRow[data-arg="0000000000000005"]')).to_have_count(1)
            release_window_gate()
            expect(p.locator('#dialog')).to_be_visible()
            expect(p.locator('#historyRows .historyRow')).to_have_count(1)
            expect(p.locator('#historyRows .historyRow[data-arg="0000000000000005"]')).to_have_count(1)

            # 5b-iii. Rapid close-button click + immediate Ctrl+K in the same event turn:
            # Late native <dialog> close event must NOT invalidate the newly opened history dialog,
            # stall search on "正在查找…", or disable clicking an old item.
            p.evaluate("""() => {
                const closeBtn = document.querySelector('#dialog [data-act="close"]')
                if (!closeBtn) throw new Error('missing dialog close button')
                closeBtn.click()
                document.dispatchEvent(new KeyboardEvent('keydown', { key: 'k', ctrlKey: true, bubbles: true, cancelable: true }))
            }""")
            p.evaluate('() => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)))')
            expect(p.locator('#dialog')).to_be_visible()
            expect(p.locator('#dialog')).to_have_attribute('data-history', '1')
            expect(p.locator('#historyRows .historyRow')).to_have_count(40)
            expect(p.locator('#historyMeta')).not_to_contain_text('正在查找')
            p.locator('#historySearch').fill('Alpha-Early-Needle')
            expect(p.locator('#historyRows .historyRow')).to_have_count(1)
            expect(p.locator('#historyRows .historyRow[data-arg="0000000000000005"]')).to_have_count(1)

            # 6. Click early match #5 -> bounded API (35) + bounded DOM (35, never 1200) + focus + draft preserved.
            win_before=len(window_api_sizes)
            p.locator('#historyRows .historyRow[data-arg="0000000000000005"]').click()
            expect(p.locator('#dialog')).not_to_be_visible()
            expect(p.locator('.historyBar')).to_be_visible()
            expect(p.locator('#msg-0000000000000005')).to_have_class(__import__('re').compile(r'\bfocus\b'))
            assert len(window_api_sizes)>win_before and window_api_sizes[-1]==35, window_api_sizes
            dom_count=p.locator('#stream .msg, #stream .event').count()
            assert dom_count==35, f'expected bounded 35 DOM nodes around #5, got {dom_count}'
            assert p.locator('#msg-0000000000000001').count()==1
            assert p.locator('#msg-0000000000000035').count()==1
            assert p.locator('#msg-0000000000001200').count()==0
            expect(p.locator('#prompt')).to_have_value(draft_text)
            if screenshot_dir:
                p.screenshot(path=str(Path(screenshot_dir)/'history-early-context.png'))

            # 6b. Cancelling a slow jump via Escape while already in a historical window preserves that existing window.
            p.keyboard.press('Control+k')
            expect(p.locator('#dialog')).to_be_visible()
            p.locator('#historySearch').fill('ALPHA-LATEST-TAIL')
            expect(p.locator('#historyRows .historyRow[data-arg="0000000000001200"]')).to_have_count(1)
            install_window_gate('around', '0000000000001200')
            p.locator('#historyRows .historyRow[data-arg="0000000000001200"]').click()
            p.wait_for_function('() => window.__slowWindowReady === true', timeout=3000)
            p.keyboard.press('Escape')
            expect(p.locator('#dialog')).not_to_be_visible()
            release_window_gate()
            expect(p.locator('.historyBar')).to_be_visible()
            assert p.locator('#stream .msg, #stream .event').count()==35
            assert p.locator('#msg-0000000000000005').count()==1
            assert p.locator('#msg-0000000000001200').count()==0
            expect(p.locator('#prompt')).to_have_value(draft_text)

            # 6c. Delayed newerWindow + switching to Settings must neither hijack Settings nor mutate the historical window.
            install_window_gate('newer')
            p.locator('#stream [data-act="newerWindow"]').click()
            p.wait_for_function('() => window.__slowWindowReady === true', timeout=3000)
            p.locator('#side .nav[data-arg="settings"]').click()
            expect(p.locator('#view')).to_have_class('scroll')
            expect(p.locator('#config')).to_be_visible()
            release_window_gate()
            expect(p.locator('#view')).to_have_class('scroll')
            expect(p.locator('#config')).to_be_visible()
            p.locator('#side .nav[data-arg="chat"]').click()
            expect(p.locator('#view')).to_have_class('chatView')
            expect(p.locator('.historyBar')).to_be_visible()
            assert p.locator('#stream .msg, #stream .event').count()==35
            assert p.locator('#msg-0000000000000005').count()==1
            assert p.locator('#msg-0000000000000075').count()==0
            expect(p.locator('#prompt')).to_have_value(draft_text)

            # 7. Step newer and older segments while keeping DOM strictly bounded <= 120 and draft intact.
            p.locator('#stream [data-act="newerWindow"]').click()
            expect(p.locator('#msg-0000000000000075')).to_have_count(1)
            assert p.locator('#stream .msg, #stream .event').count()==75
            expect(p.locator('#prompt')).to_have_value(draft_text)

            p.locator('#stream [data-act="newerWindow"]').click()
            expect(p.locator('#msg-0000000000000115')).to_have_count(1)
            assert p.locator('#stream .msg, #stream .event').count()==115
            p.locator('#stream [data-act="newerWindow"]').click()
            expect(p.locator('#msg-0000000000000155')).to_have_count(1)
            assert p.locator('#stream .msg, #stream .event').count()<=120
            expect(p.locator('#stream [data-act="olderWindow"]')).to_be_visible()
            p.locator('#stream [data-act="olderWindow"]').click()
            p.wait_for_timeout(150)
            assert p.locator('#stream .msg, #stream .event').count()<=120
            expect(p.locator('#prompt')).to_have_value(draft_text)

            # 8. Delayed olderWindow invalidated by returning to latest -> historyBar clears, latest 120 restored,
            # late older response must NOT re-enter history view or pollute latest 120, draft preserved, can continue chatting.
            p.locator('#stream [data-act="newerWindow"]').click()
            expect(p.locator('#stream [data-act="olderWindow"]')).to_be_visible()
            install_window_gate('older')
            p.locator('#stream [data-act="olderWindow"]').click()
            p.wait_for_function('() => window.__slowWindowReady === true', timeout=3000)
            p.locator('.historyBar [data-act="latestChat"]').click()
            expect(p.locator('.historyBar')).to_have_count(0)
            expect(p.locator('#msg-0000000000001200')).to_be_visible()
            release_window_gate()
            expect(p.locator('.historyBar')).to_have_count(0)
            expect(p.locator('#msg-0000000000001200')).to_be_visible()
            assert p.locator('#stream .msg, #stream .event').count()==120
            expect(p.locator('#prompt')).to_have_value(draft_text)
            if screenshot_dir:
                p.screenshot(path=str(Path(screenshot_dir)/'history-returned-latest.png'))

            # Continue chatting after returning to latest (local command does not call external model).
            p.locator('#prompt').fill('/状态')
            p.locator('#prompt').press('Enter')
            expect(p.locator('[data-act=send]')).to_be_visible(timeout=5000)
            expect(p.locator('#stream')).to_contain_text('本机')

            # 9. Restart persistence: draft + bounded latest 120 + early search still works.
            p.locator('#prompt').fill('重启验证草稿-1200')
            p.wait_for_timeout(350)
            stop_h();boot_h()
            expect(p.locator('#prompt')).to_have_value('重启验证草稿-1200')
            assert p.locator('#stream .msg, #stream .event').count()==120
            p.keyboard.press('Control+k')
            p.locator('#historySearch').fill('Alpha-Early-Needle')
            expect(p.locator('#historyRows .historyRow[data-arg="0000000000000005"]')).to_have_count(1)
            p.locator('#historyRows .historyRow[data-arg="0000000000000005"]').click()
            expect(p.locator('#msg-0000000000000005')).to_be_visible()
            assert p.locator('#stream .msg, #stream .event').count()==35
            expect(p.locator('#prompt')).to_have_value('重启验证草稿-1200')
            assert max(history_api_sizes)<=40, history_api_sizes
            assert max(window_api_sizes)<=120, window_api_sizes
            assert not errors, errors
        except Exception:
            if p is not None and not p.is_closed():
                print('history scale failure:',errors,p.locator('body').inner_text()[-800:])
                p.screenshot(path=os.environ.get('FLEET_FAILURE_SCREENSHOT','/tmp/failure-history.png'))
            raise
        finally:
            stop_h()
if __name__=='__main__':run()

