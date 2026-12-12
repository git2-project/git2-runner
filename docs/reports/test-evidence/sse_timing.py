"""NFR-14 through the gateway and dash-api: the job log's server-sent events.

Runs in a container on the Compose network, so the job container and this
reader share Docker's clock. Standard library only.

    python sse_timing.py <base url> <token> <owner> <repo> <job id>

The job prints "tick <unix time>" every second. For each tick line printed
after the reader connected, the delay is when its `log` event arrived minus
the printed time.
"""

import base64
import math
import sys
import time
import urllib.request

base, token, owner, repo, job = sys.argv[1:6]
delays: list[float] = []
started = time.time()  # lines printed before the reader connected are not counted
offset, partial, done = 0, "", False
deadline = time.time() + 180
while not done and time.time() < deadline:
    req = urllib.request.Request(
        f"{base}/api/repos/{owner}/{repo}/jobs/{job}/log?offset={offset}",
        headers={"Authorization": f"Bearer {token}", "Accept": "text/event-stream"},
    )
    with urllib.request.urlopen(req, timeout=40) as resp:
        event, ident, data = None, None, ""
        for raw in resp:
            line = raw.decode().rstrip("\r\n")
            if line.startswith("event:"):
                event = line[6:].strip()
            elif line.startswith("id:"):
                ident = line[3:].strip()
            elif line.startswith("data:"):
                data += line[5:].strip()
            elif line == "" and event:
                arrived = time.time()
                if event == "log":
                    text = partial + base64.b64decode(data).decode("utf-8", "replace")
                    lines = text.split("\n")
                    partial = lines[-1]
                    for ln in lines[:-1]:
                        ln = ln.strip()
                        if ln.startswith("tick "):
                            try:
                                printed = float(ln[5:])
                            except ValueError:
                                continue
                            if printed >= started:
                                delays.append(arrived - printed)
                if ident is not None:
                    offset = int(ident)
                if event == "end":
                    done = True
                    break
                if event == "error":
                    time.sleep(1)
                event, ident, data = None, None, ""

if not delays:
    print("no tick lines arrived")
    sys.exit(1)
s = sorted(delays)


def rank(p):
    return s[max(math.ceil(p * len(s)) - 1, 0)]


print(f"NFR-14 through the gateway and dash-api (SSE) over {len(s)} lines: "
      f"p50 {rank(0.5) * 1000:.0f} ms, p95 {rank(0.95) * 1000:.0f} ms, max {s[-1] * 1000:.0f} ms (limit 2000 ms)")
sys.exit(0 if s[-1] <= 2.0 else 1)
