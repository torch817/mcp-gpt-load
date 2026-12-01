#!/usr/bin/env python3
"""Drive the packaged binary over stdio against the local fake API.

Usage (from the repository root):

    go build -tags manual -o dist/fakeapi ./tests/manual
    dist/fakeapi &                       # fake GPT Load API on 127.0.0.1:18999
    python3 scripts/stdio_demo.py

It writes dist/demo/transcript.jsonl (the raw JSON-RPC lines) and
dist/demo/state/ (journal + artifacts). No real GPT Load instance is used.
"""
import json
import os
import pathlib
import subprocess
import sys

ROOT = pathlib.Path(__file__).resolve().parent.parent
WORK = ROOT / "dist" / "demo"
BIN = ROOT / "dist" / "gpt-load-mcp"


def main() -> int:
    WORK.mkdir(parents=True, exist_ok=True)
    config = {
        "instances": [{
            "id": "demo",
            "base_url": os.environ.get("FAKEAPI_URL", "http://127.0.0.1:18999"),
            "auth_key_env": "GPTLOAD_DEMO_KEY",
            "allow_insecure_http": True,
            "default": True,
        }],
        "policy": {
            "role": "secret-operator",
            "allow_unapproved_apply": False,
            "allowed_probe_targets": ["127.0.0.1"],
        },
        "state_dir": str(WORK / "state"),
        "artifacts": {"root": str(WORK / "state" / "artifacts"), "ttl_hours": 1},
    }
    config_path = WORK / "config.json"
    config_path.write_text(json.dumps(config, indent=2))

    env = dict(os.environ, GPTLOAD_DEMO_KEY="test-auth-key")
    proc = subprocess.Popen(
        [str(BIN), "serve", "--config", str(config_path)],
        stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
        text=True, bufsize=1, env=env,
    )
    transcript = []

    def send(msg):
        proc.stdin.write(json.dumps(msg) + "\n")
        proc.stdin.flush()

    def recv():
        line = proc.stdout.readline()
        if not line:
            print("server died:\n" + proc.stderr.read(), file=sys.stderr)
            sys.exit(1)
        obj = json.loads(line)
        transcript.append(obj)
        return obj

    send({"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {
        "protocolVersion": "2025-06-18", "capabilities": {},
        "clientInfo": {"name": "demo", "version": "1"}}})
    init = recv()
    print("initialize ->", init["result"]["serverInfo"], init["result"]["protocolVersion"])
    send({"jsonrpc": "2.0", "method": "notifications/initialized"})

    send({"jsonrpc": "2.0", "id": 2, "method": "tools/list", "params": {}})
    print("tools/list ->", len(recv()["result"]["tools"]), "tools")

    def call(i, name, args):
        send({"jsonrpc": "2.0", "id": i, "method": "tools/call",
              "params": {"name": name, "arguments": args}})
        result = recv()["result"]
        if result.get("isError"):
            body = json.loads(result["content"][0]["text"])
            print(f"{name} -> ERROR {body['code']}: {body['message'][:110]}")
            return None
        return result.get("structuredContent") or {}

    sc = call(3, "gptload_connection_check", {})
    print("connection_check ->", sc["instances"][0]["diagnosis"])

    sc = call(4, "gptload_groups_list", {"page": 1, "page_size": 20})
    print("groups_list ->", sc["pagination"]["total_items"], "groups;",
          [i["name"] for i in sc["data"]["items"]])

    sc = call(5, "gptload_route_inspect", {"protocol": "openai-completions", "external_model": "gpt-x", "access_key_id": 10})
    print("route_inspect -> routable", sc["routable"], "revision", sc["snapshot_revision"],
          "groups", len(sc["groups"] or []))

    sc = call(6, "gptload_usage_summary", {"from_ms": 1733000000000, "to_ms": 1733086400000})
    print("usage_summary -> nanoUSD", sc["usage"]["summary"]["estimated_cost_nano_usd"],
          "| quality notes", len(sc["data_quality"] or []))

    sc = call(7, "gptload_credential_reveal", {"group_id": 1, "credential_id": 1})
    print("credential_reveal -> artifact", sc["artifact"]["id"], sc["artifact"]["kind"],
          "| data is", sc.get("data"))

    sc = call(8, "gptload_change_preview", {
        "summary": "disable alpha",
        "steps": [{"op": "group_settings_update", "group_id": 1, "enabled": False}]})
    plan_id = sc["plan_id"]
    print("change_preview -> plan", plan_id, "reversible", sc["reversible"],
          "approval", sc["approval_state"])

    sc = call(9, "gptload_change_apply", {"plan_id": plan_id})
    print("change_apply(no approval) -> refused as expected" if sc is None else sc)

    subprocess.run([str(BIN), "approve", plan_id, "--config", str(config_path)],
                   check=True, env=env)

    sc = call(10, "gptload_change_apply", {"plan_id": plan_id})
    print("change_apply(approved) -> status", sc["status"], "steps",
          [(s["status"], s["readback_observed"]) for s in sc["steps"]])

    sc = call(11, "gptload_operation_reconcile", {"plan_id": plan_id})
    print("reconcile -> verdict", sc["verdict"], [(s["op"], s["verdict"]) for s in sc["steps"]])

    proc.stdin.close()
    proc.wait(timeout=10)
    print("server stderr:", proc.stderr.read().strip())
    (WORK / "transcript.jsonl").write_text("\n".join(json.dumps(t) for t in transcript))
    print("transcript ->", WORK / "transcript.jsonl", f"({len(transcript)} messages)")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
