# computer-use OCR Sidecar (RapidOCR)

轻量级本地 OCR 侧车服务，基于 `rapidocr-onnxruntime`（运行飞桨 PP-OCRv4/v5 模型权重）与 Python 标准库 `http.server`，为 `computer-use` 提供离线的 `click_text` / `wait_for_text` / `desktop_state(include_ocr=true)` 能力，保持 Go 主程序零 CGO 单二进制。

## 安装与启动

```bash
cd tools/ocr-sidecar
python3 -m venv .venv
source .venv/bin/activate
pip install -r requirements.txt

# CPU 启动（默认监听 127.0.0.1:18640）
python server.py

# 若已安装 onnxruntime-gpu（如本机 RTX 3060），可开启 CUDA 加速：
python server.py --use-cuda
```

## 快速验证

```bash
curl -s http://127.0.0.1:18640/health
curl -s -X POST --data-binary @../../probe.jpg http://127.0.0.1:18640/ocr | head -c 500
```

## 与 `computer-use mcp` 联用

```bash
./bin/computer-use mcp -ocr-url http://127.0.0.1:18640
```
