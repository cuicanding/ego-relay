import base64, json, sys, time
from websocket import create_connection
url, token = sys.argv[1], sys.argv[2]
ws = create_connection(url, header=[f'Authorization: Bearer {token}'], timeout=10)
print('connected')
def recv():
    return json.loads(ws.recv())
started = recv()
print('first', started.get('type'))
assert started.get('type') == 'started', started
buffer = ''
events = []
def pump_until(pred, timeout=10):
    global buffer
    end = time.time() + timeout
    while time.time() < end:
        ws.settimeout(max(0.1, end - time.time()))
        msg = recv()
        t = msg.get('type')
        if t == 'stdout':
            buffer += base64.b64decode(msg['data']).decode('utf-8')
            while '\n' in buffer:
                line, buffer = buffer.split('\n', 1)
                if line.strip():
                    ev = json.loads(line)
                    events.append(ev)
                    if pred(ev):
                        return ev
        elif t == 'done':
            raise SystemExit(f'done before predicate: {msg}')
        elif t == 'error':
            raise SystemExit(f'error: {msg}')
    raise SystemExit('timeout')
pump_until(lambda e: e.get('type') == 'ready')
print('ready', events[-1])
pump_until(lambda e: e.get('type') == 'frame_end')
print('frame got, total events', len(events))
ws.send(json.dumps({'type':'live_input','payload':json.dumps({'op':'text','text':'hello-live'})}))
ws.send(json.dumps({'type':'live_input','payload':json.dumps({'op':'stop'})}))
pump_until(lambda e: e.get('type') == 'text_ack')
print('text ack', events[-1])
# wait for done, collecting trailing frames
while True:
    msg = recv()
    if msg.get('type') == 'done':
        print('done', msg)
        assert msg.get('code', 0) == 0
        break
    if msg.get('type') == 'stdout':
        buffer += base64.b64decode(msg['data']).decode('utf-8')
        while '\n' in buffer:
            line, buffer = buffer.split('\n', 1)
            if line.strip():
                events.append(json.loads(line))
                if events[-1].get('type') == 'handoff':
                    print('handoff seen')
ws.close()
print('live ws test ok')
