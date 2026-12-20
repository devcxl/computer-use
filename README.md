# computer-use

轻量级 Linux X11 桌面自动化工具（纯 Go、零 CGO 单二进制），面向 Manjaro + Xfce + X11 与云端 OpenAI 兼容 VLM。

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
sudo pacman -S xsel xorg-xrandr

# 运行离线单元测试（含竞态检测）
go test -race ./...

# 编译零 CGO 单二进制
CGO_ENABLED=0 go build -o bin/computer-use ./cmd/computer-use
```

## 快速上手

```bash
# 1. M0 环境探针（只读验证截屏、活动窗口与 xsel 剪贴板）
./bin/computer-use probe -out probe.jpg

# 2. M1 端到端冒烟（隔离终端 + 中英文粘贴 + 双阶段帧差校验 + 日志落盘）
./bin/computer-use smoke -keep-terminal

# 3. MCP 模式（供外部 Agent 如 Claude Code / Cursor / Antigravity 调用）
./bin/computer-use mcp -coord-scale grid_1000 -max-dim 1024

# 4. 独立运行云端 VLM 循环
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
