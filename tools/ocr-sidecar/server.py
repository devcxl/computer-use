#!/usr/bin/env python3
"""Minimal local HTTP OCR sidecar for computer-use (RapidOCR + stdlib http.server).

Endpoints:
  GET  /health -> {"status": "ok", "engine": "rapidocr-onnxruntime"}
  POST /ocr    -> body: raw JPEG/PNG bytes; returns {"elapsed_ms": int, "items": [...]}
"""

from __future__ import annotations

import argparse
import io
import json
import sys
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any

MAX_BODY_BYTES = 20 * 1024 * 1024  # 20 MiB


def _polygon_to_bbox(poly: Any) -> dict[str, int]:
    xs = [float(p[0]) for p in poly]
    ys = [float(p[1]) for p in poly]
    x0 = int(round(min(xs)))
    y0 = int(round(min(ys)))
    x1 = int(round(max(xs)))
    y1 = int(round(max(ys)))
    return {
        "x": max(0, x0),
        "y": max(0, y0),
        "width": max(1, x1 - x0),
        "height": max(1, y1 - y0),
    }


def _create_engine(use_cuda: bool):
    from rapidocr_onnxruntime import RapidOCR

    kwargs: dict[str, Any] = {}
    if use_cuda:
        kwargs["det_use_cuda"] = True
        kwargs["cls_use_cuda"] = True
        kwargs["rec_use_cuda"] = True

    try:
        engine = RapidOCR(**kwargs)
    except Exception as exc:
        if use_cuda:
            print(f"[ocr-sidecar] CUDA init failed ({exc}), falling back to CPU", file=sys.stderr)
            engine = RapidOCR()
        else:
            raise

    # Warm up ONNX session using a tiny valid PNG so the first real request is fast.
    try:
        import numpy as np

        dummy = np.full((64, 128, 3), 255, dtype=np.uint8)
        engine(dummy)
    except Exception as exc:
        print(f"[ocr-sidecar] warmup warning: {exc}", file=sys.stderr)

    return engine


def main() -> None:
    parser = argparse.ArgumentParser(description="computer-use RapidOCR HTTP sidecar")
    parser.add_argument("--host", default="127.0.0.1", help="bind host (default: 127.0.0.1)")
    parser.add_argument("--port", type=int, default=18640, help="bind port (default: 18640)")
    parser.add_argument("--use-cuda", action="store_true", help="enable ONNX Runtime CUDA EP if available")
    args = parser.parse_args()

    t0 = time.perf_counter()
    engine = _create_engine(args.use_cuda)
    infer_lock = threading.Lock()
    print(
        f"[ocr-sidecar] RapidOCR ready in {int((time.perf_counter() - t0) * 1000)} ms "
        f"on http://{args.host}:{args.port} (cuda={args.use_cuda})",
        file=sys.stderr,
        flush=True,
    )

    class Handler(BaseHTTPRequestHandler):
        def log_message(self, fmt: str, *log_args: Any) -> None:
            # Keep stderr concise; errors still printed explicitly.
            return

        def _send_json(self, code: int, payload: dict[str, Any]) -> None:
            raw = json.dumps(payload, ensure_ascii=False).encode("utf-8")
            self.send_response(code)
            self.send_header("Content-Type", "application/json; charset=utf-8")
            self.send_header("Content-Length", str(len(raw)))
            self.end_headers()
            self.wfile.write(raw)

        def do_GET(self) -> None:
            if self.path.rstrip("/") == "/health":
                self._send_json(200, {"status": "ok", "engine": "rapidocr-onnxruntime"})
                return
            self._send_json(404, {"error": "not found"})

        def do_POST(self) -> None:
            if self.path.rstrip("/") != "/ocr":
                self._send_json(404, {"error": "not found"})
                return

            try:
                length = int(self.headers.get("Content-Length", "0"))
            except ValueError:
                self._send_json(400, {"error": "invalid Content-Length"})
                return

            if length <= 0 or length > MAX_BODY_BYTES:
                self._send_json(400, {"error": f"invalid body size {length} (max {MAX_BODY_BYTES})"})
                return

            img_bytes = self.rfile.read(length)
            t_start = time.perf_counter()
            try:
                with infer_lock:
                    result, _ = engine(img_bytes)
            except Exception as exc:
                print(f"[ocr-sidecar] inference error: {exc}", file=sys.stderr, flush=True)
                self._send_json(500, {"error": str(exc)})
                return

            items: list[dict[str, Any]] = []
            if result:
                for entry in result:
                    if not entry or len(entry) < 3:
                        continue
                    poly, text, score = entry[0], entry[1], entry[2]
                    if not text:
                        continue
                    items.append(
                        {
                            "text": str(text),
                            "score": float(score),
                            "box": _polygon_to_bbox(poly),
                        }
                    )

            elapsed_ms = int(round((time.perf_counter() - t_start) * 1000))
            self._send_json(200, {"elapsed_ms": elapsed_ms, "items": items})

    # Ensure io import stays available for future multipart extensions if needed.
    _ = io.BytesIO
    httpd = ThreadingHTTPServer((args.host, args.port), Handler)
    try:
        httpd.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        httpd.server_close()


if __name__ == "__main__":
    main()
