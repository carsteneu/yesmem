#!/usr/bin/env python3
"""Capture server for Gemini Interactions requests (path, headers, body) with a
canned Interactions answer.

Used by the Gemini adapter's end-to-end check: point opencode's google provider
baseURL at the proxy, point the proxy's provider_targets["google"] at this
server, and every request that reaches the upstream is logged as one JSON line.

The answer is deliberately not constant: the first turn streams a function_call
step, every later turn (one whose input already carries a function_result) streams
plain text. That makes opencode send a second request with a tool result, which is
exactly the history shape the adapter has to translate back.

Run: python3 scripts/gemini-capture.py <port> <logfile>
"""
import json
import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

LOG = sys.argv[2] if len(sys.argv) > 2 else "/tmp/gemini-capture.log"


def has_function_result(body):
    steps = body.get("input")
    if not isinstance(steps, list):
        return False
    for step in steps:
        if isinstance(step, dict) and step.get("type") == "function_result":
            return True
    return False


def interaction_answer(step_list, usage):
    return {
        "id": "v1_capture",
        "object": "interaction",
        "status": "requires_action" if any(s.get("type") == "function_call" for s in step_list) else "completed",
        "model": "gemini-3.8-flash",
        "created": "2026-12-08T14:00:00Z",
        "updated": "2026-12-08T14:00:00Z",
        "steps": step_list,
        "usage": usage,
    }


USAGE = {"total_input_tokens": 120, "total_output_tokens": 6, "total_cached_tokens": 40, "total_tokens": 126}


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, fmt, *args):
        pass

    def do_POST(self):
        length = int(self.headers.get("Content-Length") or 0)
        raw = self.rfile.read(length).decode("utf-8", "replace")
        record = {
            "method": "POST",
            "path": self.path,
            "headers": {k.lower(): v for k, v in self.headers.items()},
            "body": raw,
        }
        with open(LOG, "a") as fh:
            fh.write(json.dumps(record) + "\n")

        try:
            body = json.loads(raw)
        except ValueError:
            body = {}

        use_tool = not has_function_result(body)
        if use_tool:
            steps = [
                {"type": "function_call", "id": "call_capture_1", "name": "bash",
                 "arguments": {"command": "echo tool-roundtrip-ok", "description": "print a marker"}},
            ]
        else:
            steps = [
                {"type": "model_output", "content": [{"type": "text", "text": "TOOL-RESULT-SEEN"}]},
            ]

        if body.get("stream"):
            events = [
                {"interaction": {"id": "v1_capture", "object": "interaction", "status": "in_progress",
                                 "model": "gemini-3.8-flash"}, "event_type": "interaction.created"},
                {"interaction_id": "v1_capture", "status": "in_progress", "event_type": "interaction.status_update"},
            ]
            for index, step in enumerate(steps):
                # step.start announces only the step type; for a function call it
                # carries id/name with empty arguments, the payload arrives in the
                # deltas. Text is delivered by deltas only — repeating it in the
                # start event makes the client render it twice.
                start = {"type": step["type"]}
                if step.get("type") == "function_call":
                    start.update({"id": step["id"], "name": step["name"], "arguments": {}})
                events.append({"index": index, "step": start, "event_type": "step.start"})
                if step.get("type") == "function_call":
                    events.append({"index": index, "event_type": "step.delta",
                                   "delta": {"type": "arguments_delta", "arguments": json.dumps(step["arguments"])}})
                else:
                    text = "".join(part.get("text", "") for part in step.get("content", []))
                    events.append({"index": index, "event_type": "step.delta",
                                   "delta": {"type": "text", "text": text}})
                events.append({"index": index, "event_type": "step.stop"})
            events.append({"interaction": {"id": "v1_capture", "object": "interaction",
                                           "status": "requires_action" if use_tool else "completed",
                                           "model": "gemini-3.8-flash", "usage": USAGE},
                           "event_type": "interaction.completed"})

            payload = ""
            for event in events:
                payload += "event: %s\n" % event["event_type"]
                payload += "data: %s\n\n" % json.dumps(event)
            payload += "event: done\ndata: [DONE]\n\n"
            data = payload.encode()
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)
            return

        data = json.dumps(interaction_answer(steps, USAGE)).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)


if __name__ == "__main__":
    port = int(sys.argv[1]) if len(sys.argv) > 1 else 9311
    ThreadingHTTPServer(("127.0.0.1", port), Handler).serve_forever()
