package runner

// Codex SOP fixtures speak the same app-server protocol as the runtime.
const codexSOPFixturePython = `import json,sys,pathlib,re
for cfg in pathlib.Path(".agentflow/config").glob("*/mcp.json"):
    for name in re.findall(r"\.agentflow/gate-results/[^\"]+\.json",cfg.read_text()):
        path=pathlib.Path(name);path.parent.mkdir(parents=True,exist_ok=True)
        path.write_text(json.dumps({"decision":"pass","reason":"fixture-authenticated"}))
def emit(value): print(json.dumps(value),flush=True)
for line in sys.stdin:
    request=json.loads(line);method=request.get("method")
    if method=="initialize":
        assert request["params"]["clientInfo"]["name"]=="agentflow"
        emit({"id":request["id"],"result":{"userAgent":"fixture"}})
    elif method in ("thread/start","thread/resume"):
        emit({"id":request["id"],"result":{"thread":{"id":"fixture-thread"},"approvalsReviewer":"user","approvalPolicy":{"granular":{}}}})
    elif method=="turn/start":
        emit({"id":request["id"],"result":{"turn":{"id":"fixture-turn"}}})
        emit({"method":"item/completed","params":{"threadId":"fixture-thread","turnId":"fixture-turn","item":{"type":"agentMessage","text":"fixture-authenticated"}}})
        emit({"method":"turn/completed","params":{"threadId":"fixture-thread","turn":{"id":"fixture-turn","status":"completed"}}})`
