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
        calls.append(json.loads(self.rfile.read(int(self.headers['Content-Length']))))
        self.send_response(200)
        self.send_header('Content-Type','text/event-stream')
        self.end_headers()
        for msg in ['**收到**','，已按要求回复。','<img src=x onerror=alert(1)>']:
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
        errors=[]
        bin_dir=Path(tmp)/"bin"
        bin_dir.mkdir()
        for app in ("codex","agy","opencode","claude"):
            target=bin_dir/app
            if app=="claude":
                target.write_text("""#!/usr/bin/env python3
import json, sys
if "--version" in sys.argv:
    print("test-version")
    sys.exit(0)
prompt = sys.stdin.read()
if "FAIL_STEP_MARKER" in prompt:
    sys.stderr.write("RAW_ERR_SECRET_MARKER_8821\\n")
    sys.exit(1)
print(json.dumps({"result": "SYNTHETIC_OUTPUT_PRIVACY_MARKER_7741 completed"}))
""")
            else:
                target.write_text("#!/bin/sh\necho test-version\n")
            target.chmod(0o700)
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
        env=dict(os.environ,FLEET_TEST_DIR=tmp,PATH=str(bin_dir)+":"+os.environ['PATH'])
        def boot():
            nonlocal p,proc
            proc=subprocess.Popen([os.environ.get('FLEET_DEV','/tmp/fleet-dev')],env=env,stdout=subprocess.PIPE,text=True)
            url=proc.stdout.readline().strip()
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
            for w,h in [(840,580),(1280,780),(1920,1080)]:
                p.set_viewport_size(dict(width=w,height=h))
                for tab in ['chat','hosts','settings','memory','build','runs']:
                    go(tab)
                    assert p.locator('#view').evaluate('v=>v.scrollWidth<=v.clientWidth+1'),(w,tab)
            assert not errors,errors
            print('PASS · 2 boots, decoupled API/SSH settings + failures + refresh + restart + disconnect, memory + draft persistence, local commands, streaming, recall, history, output filtering, templates, two-step workflow, results, export, theme, 3 sizes, project scopes, agent shortcut, loop stop, diagnostics')
        except Exception:
            if p is not None and not p.is_closed():
                print(errors,p.locator('body').inner_text()[-800:])
                p.screenshot(path=os.environ.get('FLEET_FAILURE_SCREENSHOT','/tmp/failure.png'))
            raise
        finally:
            stop();browser.close();server.shutdown()
if __name__=='__main__':run()

