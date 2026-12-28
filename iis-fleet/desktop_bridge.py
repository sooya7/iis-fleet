"""Small, closed RPC interface for the Windows client. Reads one request from stdin."""
import json
import re
import sys
import uuid
import subprocess
from pathlib import Path
import fleet
import node


def request(q):
    op = q['op']
    if op in ('list','nodes','submit'):
        args=[sys.executable,str(fleet.BASE/'fleet.py'),op]
        data=None
        if op=='submit':
            if not re.fullmatch('[0-9a-f]{32}',q['key']):
                raise ValueError("key")
            args+=['-','--key',q['key']]
            data=json.dumps(q['plan']).encode()
        p=subprocess.run(args,input=data,capture_output=True,timeout=45)
        if p.returncode and not (op=='nodes' and p.stdout):
            raise ValueError('控制端拒绝请求，检查工作流、节点和提交编号')
        return json.loads(p.stdout)
    if op not in ('show','cancel','resume','lookup'):
        raise ValueError("未知操作")
    key=q['key']
    if not re.fullmatch('[0-9a-f]{32}',key):
        raise ValueError('任务编号不正确')
    if op=='lookup':
        key=uuid.uuid5(uuid.NAMESPACE_URL,'iis-fleet/'+key).hex
    run=fleet.getrun(key)
    if op in ('cancel','resume'):
        if op=='cancel':
            (run/'cancel').touch()
        elif (run/'version').exists() and node.read(run/'version')!=fleet.DIGEST:
            raise ValueError("任务所属版本已改变")
        lock=node.lock(run/'monitor.lock')
        if lock:
            lock.close()
            fleet.background(run)
    return fleet.report(run)


if __name__=='__main__':
    import os
    os.umask(0o077)
    try:
        print(json.dumps(request(json.load(sys.stdin))))
    except Exception as e:
        print(json.dumps({'error':str(e)[:300]}))

