#!/usr/bin/env python3
import base64, json, os, re, sys, time, zlib, struct

def png_bytes():
    def chunk(tag, data):
        return struct.pack('>I', len(data)) + tag + data + struct.pack('>I', zlib.crc32(tag + data) & 0xffffffff)
    raw = b'\x00\xff\x00\x00'
    return (b'\x89PNG\r\n\x1a\n' + chunk(b'IHDR', struct.pack('>IIBBBBB', 1, 1, 8, 2, 0, 0, 0)) +
            chunk(b'IDAT', zlib.compress(raw)) + chunk(b'IEND', b''))

script = sys.stdin.read()
m = re.search(r'const CMD_FILE = (".*?");', script)
if not m:
    print('not a live script', file=sys.stderr)
    sys.exit(9)
cmd_file = json.loads(m.group(1))
e = re.search(r'const EVENT_FILE = (".*?");', script)
if not e:
    print('live script has no event file', file=sys.stderr)
    sys.exit(9)
event_file = json.loads(e.group(1))
def emit(o):
    # Real ego-browser buffers console/stdout until exit, so the connector
    # tails the sidecar event file instead. Emulate that path here.
    with open(event_file, 'a', encoding='utf-8') as f:
        f.write(json.dumps(o) + '\n')
emit({'type':'ready','space':'mock-space','page':'p1'})
img = base64.b64encode(png_bytes()).decode()
for i in range(2):
    emit({'type':'frame_start','id':i+1,'viewport':{'width':1,'height':1,'title':'mock','url':'https://example.test/'}})
    emit({'type':'frame_chunk','id':i+1,'data':img})
    emit({'type':'frame_end','id':i+1})
    time.sleep(0.05)
seen = 0
deadline = time.time() + 15
while time.time() < deadline:
    try:
        lines = open(cmd_file, encoding='utf-8').read().splitlines()
    except FileNotFoundError:
        lines = []
    for line in lines[seen:]:
        try: cmd = json.loads(line)
        except Exception: continue
        emit({'type':'echo','cmd':cmd})
        if cmd.get('op') == 'text':
            emit({'type':'text_ack','text':cmd.get('text','')})
        if cmd.get('op') == 'stop':
            emit({'type':'handoff'})
            sys.exit(0)
    seen = len(lines)
    time.sleep(0.05)
print('timeout waiting for stop', file=sys.stderr)
sys.exit(9)
