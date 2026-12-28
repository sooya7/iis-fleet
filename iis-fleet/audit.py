"""Example local adapter. Summarize explicit health handoffs, without network access."""
import json
import sys


def summarize(request):
    rows = []
    for line in request['prompt'].split('\n\n')[1:]:
        part = json.loads(line)
        report = json.loads(part['data'])
        if not isinstance(report['agents'],list) or type(report['freeMiB']) is not int:
            raise ValueError('expected a health record')
        rows.append(dict(source=part['source'],cliCount=len(report['agents']),
                         freeMiB=report['freeMiB'],load1=report['load1']))
    if not rows:
        raise ValueError('at least one health record required')
    return rows


if __name__ == '__main__':
    print(json.dumps(dict(result=json.dumps(summarize(json.load(sys.stdin))))))
