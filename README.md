# computer-use

轻量级 Linux X11 桌面自动化工具（Go 单二进制，内置 ONNX Runtime PP-OCRv4 中文语义定位），面向 Manjaro + Xfce + X11 与外部 MCP Agent / 云端 OpenAI 兼容 VLM。

## 文档导航

- 完整设计稿：[DESIGN.md](./DESIGN.md)
- 使用指南：[docs/guide/getting-started.md](./docs/guide/getting-started.md)
- MCP 模式接入指南：[docs/guide/mcp.md](./docs/guide/mcp.md)
- 配置指南：[docs/guide/configuration.md](./docs/guide/configuration.md)
- 安全护栏与急停：[docs/guide/safety.md](./docs/guide/safety.md)
- 架构与实现原理：[docs/guide/architecture.md](./docs/guide/architecture.md)

### 本地预览 VitePress 文档站点

```bash
cd docs
pnpm install
pnpm run dev
```

## 快速构建与测试

```bash
# 系统依赖（Manjaro / Arch）
sudo pacman -S xsel xorg-xrandr onnxruntime

# 运行离线单元测试（含竞态检测）
go test -race ./...

# 编译单二进制（默认启用内嵌 ONNX OCR；若不需要内嵌 OCR 可用 CGO_ENABLED=0）
go build -o bin/computer-use ./cmd/computer-use
```

## 发布与打包

- Release 默认产物 `computer-use_vX.Y.Z_linux_amd64` 为启用 CGO 与内嵌 ONNX Runtime 的完整功能版（运行期需系统安装 `onnxruntime` 对应包）；另提供 `_static` 静态便携版。
- Arch Linux 包：`computer-use_vX.Y.Z-1-x86_64.pkg.tar.zst`，PKGBUILD 位于 `packaging/arch/PKGBUILD`，本地可在该目录执行 `makepkg -si` 构建安装。

## 快速上手

```bash
# 1. M0 环境探针（只读验证截屏、活动窗口与 xsel 剪贴板）
./bin/computer-use probe -out probe.jpg

# 2. 一次性下载内嵌 PP-OCRv4 中文模型（~15 MB 到 ~/.cache/computer-use/ocr/）
./bin/computer-use ocr-init
./bin/computer-use ocr-probe probe.jpg   # 可选：本地验证识别速度与准确率

# 3. M1 端到端冒烟（隔离终端 + 中英文粘贴 + 双阶段帧差校验 + 日志落盘）
./bin/computer-use smoke -keep-terminal

# 4. MCP 模式（自动加载内嵌 OCR，供 Claude Code / Cursor / OpenCode / Antigravity 调用）
./bin/computer-use mcp -coord-scale grid_1000 -max-dim 896

# 5. 独立运行云端 VLM 循环
export CU_BASE_URL="https://dashscope.aliyuncs.com/compatible-mode/v1"
export CU_API_KEY="sk-..."
export CU_MODEL="qwen-vl-max"
export CU_COORD_SCALE="grid_1000"
./bin/computer-use run "打开系统设置并查看显示分辨率"
```

## 安全急停

运行期间随时可通过以下方式在 30ms 内中止并自动释放按键：

- 全局急停热键：默认 **`Super+F12`**（支持 `-hotkey` / `CU_HOTKEY` 自定义，穿透菜单与全屏 Grab）
- 鼠标左上角 Fail-safe：将鼠标指针移至主屏左上角 **`(0..5, 0..5)`**
- 终端中断：`Ctrl+C`
