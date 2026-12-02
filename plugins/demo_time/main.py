#!/usr/bin/env python3
"""Minimal momo external subprocess plugin speaking NDJSON JSON-RPC 2.0 over stdio."""

import datetime
import json
import sys


WEEKDAYS = ["星期一", "星期二", "星期三", "星期四", "星期五", "星期六", "星期日"]


def now_text() -> str:
    now = datetime.datetime.now()
    wd = WEEKDAYS[now.weekday()]
    return f"{now.strftime('%Y-%m-%d %H:%M:%S')} ({wd})"


def send(obj: dict) -> None:
    sys.stdout.write(json.dumps(obj, ensure_ascii=False) + "\n")
    sys.stdout.flush()


def main() -> None:
    for raw in sys.stdin:
        line = raw.strip()
        if not line:
            continue
        try:
            req = json.loads(line)
        except Exception as exc:
            sys.stderr.write(f"invalid json: {exc}\n")
            sys.stderr.flush()
            continue

        req_id = req.get("id")
        method = req.get("method", "")

        if method == "hook.before_think":
            send({
                "jsonrpc": "2.0",
                "id": req_id,
                "result": {
                    "prompt_snippets": [f"【当前时间】{now_text()}"]
                },
            })
        elif method == "tool.execute":
            send({
                "jsonrpc": "2.0",
                "id": req_id,
                "result": {
                    "output": f"当前服务器时间为：{now_text()}"
                },
            })
        else:
            send({
                "jsonrpc": "2.0",
                "id": req_id,
                "error": {"code": -32601, "message": f"unknown method {method}"},
            })


if __name__ == "__main__":
    main()
