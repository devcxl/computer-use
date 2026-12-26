# computer-use

让 AI 帮你操作 Linux 桌面：说一句话，AI 就能打开应用、点击按钮、输入文字。它本身不聊天，而是给 Claude Code、OpenCode、Cursor 这类 AI 工具加上「眼睛和手」；也可以在命令行直接接上云端大模型执行任务。

面向 **Manjaro / Arch + Xfce + X11**（暂不支持 Wayland）。

## 三步上手

```bash
# 1. 安装系统依赖（onnxruntime-cpu 有 NVIDIA 显卡可换 onnxruntime-cuda）
sudo pacman -S xsel xorg-xrandr onnxruntime-cpu

# 2. 从 Releases 安装 Arch 包，或下载单文件二进制后放到 PATH 中
sudo pacman -U computer-use-0.3.0-1-x86_64.pkg.tar.zst

# 3. 下载本地识别模型（约 27 MB，只需一次）
computer-use ocr-init
```

然后在你常用的 AI 客户端里登记 MCP 服务（以通用 `mcp.json` 为例，路径按实际位置修改）：

```json
{
  "mcpServers": {
    "computer-use": {
      "command": "/usr/bin/computer-use",
      "args": ["mcp"],
      "env": { "DISPLAY": ":0" }
    }
  }
}
```

重启客户端后直接说：「用 computer-use 打开系统设置，看看当前显示分辨率是多少。」

> **怎么喊停**：按 `Super+F12`、把鼠标甩到屏幕左上角，或在终端按 `Ctrl+C`。你移动鼠标时工具也会自动让权。

## 文档

- [快速开始](./docs/user/getting-started.md)：三步上手、怎么喊停、常见问题
- [使用示例](./docs/user/usage.md)：怎么对 AI 提要求、常见任务示例
- [接入 AI 客户端（MCP）](./docs/user/mcp.md)：客户端配置与模型初始化
- [配置与参数](./docs/user/configuration.md)：常用环境变量、坐标标尺、云端模型端点
- [安全与急停](./docs/user/safety.md)：急停、接管让权与危险操作确认
- [名词解释](./docs/user/glossary.md)：MCP、OCR、坐标标尺等术语解释
- [MCP 参数与工具参考](./docs/dev/reference.md)：全部启动参数、工具入参与返回字段、子命令参数
- [架构与原理](./docs/dev/architecture.md)
- [语义定位与图标检测](./docs/dev/semantic-locate.md)
- [性能分析与优化](./docs/dev/performance.md)
- 完整设计稿：[DESIGN.md](./DESIGN.md)

## 技术特性

- **开箱即用的 MCP Server**：通过标准 MCP（stdio）暴露 5 个高内聚工具，兼容 Claude Code、Cursor、OpenCode 等客户端。
- **内置语义定位**：本地 OCR、AT-SPI2 无障碍树与图标检测，支持 `click_text` / `click_near` / `wait_for_text` / Set-of-Mark `mark_id`，大幅减少模型看图回合。
- **安全护栏**：黑名单热键、危险区域确认、全局急停热键（默认 `Super+F12`）、左上角 Fail-safe、物理鼠标接管（`user_takeover`）与永久熔断。
- **双阶段生效校验**：动作后按帧差确认界面是否变化，点空时返回 `nearby_targets` 辅助纠偏。
- **可审计**：支持 MCP 调用日志 `session.jsonl`，`run` / `smoke` 自动保存每步截图与决策记录。

## 安装与构建

### Arch Linux / Manjaro

```bash
# 方式一：使用 Release 中的 Arch 包
sudo pacman -U computer-use-0.3.0-1-x86_64.pkg.tar.zst

# 方式二：从本地 PKGBUILD 构建安装
sudo pacman -S --needed base-devel go onnxruntime-cpu xsel xorg-xrandr
cd packaging/arch && makepkg -si
```

### 源码构建

```bash
# 系统依赖（onnxruntime-cpu 可替换为 onnxruntime-cuda）
sudo pacman -S xsel xorg-xrandr onnxruntime-cpu

go test -race ./...
go build -trimpath -o bin/computer-use ./cmd/computer-use
# 不需要内嵌 OCR / 图标检测时可构建静态版：
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/computer-use ./cmd/computer-use
```

### Release 产物

| 产物 | 说明 |
|---|---|
| `computer-use-<ver>-1-x86_64.pkg.tar.zst` | Arch Linux 包（默认启用 ONNX） |
| `computer-use_v<ver>_linux_amd64` | 默认二进制，CGO + 内嵌 ONNX Runtime（运行期需系统 `onnxruntime`） |
| `computer-use_v<ver>_linux_amd64_static` | 静态便携版（无内嵌 OCR） |
| `computer-use_v<ver>_linux_arm64` | ARM64 静态版 |

## 验证与命令行用法

```bash
# 1. 环境探针：只读验证截屏、活动窗口与 xsel 剪贴板
./bin/computer-use probe -out probe.jpg

# 2. 一次性下载内嵌模型（PP-OCRv4 约 15 MB + OmniParser 约 12 MB，存到 ~/.cache/computer-use/ocr/）
./bin/computer-use ocr-init

# 可选：验证本地 OCR 与图标/开关检测
./bin/computer-use ocr-probe probe.jpg
./bin/computer-use ui-probe -out marked.png probe.jpg
./bin/computer-use a11y-probe

# 3. 端到端冒烟：隔离终端 + 中英文粘贴 + 帧差校验 + 日志落盘
./bin/computer-use smoke -keep-terminal

# 4. 启动 MCP Server（零参数即使用推荐默认配置，并自动启用内嵌 OCR / 图标检测 / AT-SPI2）
./bin/computer-use mcp -log-dir /tmp/cu-mcp-logs

# 5. 独立运行云端 VLM 循环
export CU_BASE_URL="https://dashscope.aliyuncs.com/compatible-mode/v1"
export CU_API_KEY="sk-..."
export CU_MODEL="qwen-vl-max"
export CU_COORD_SCALE="grid_1000"
./bin/computer-use run "打开系统设置并查看显示分辨率"
```

## MCP 工具与参数

### 暴露的工具

| 工具 | 用途 |
|---|---|
| `desktop_windows` | 通过 X11/EWMH 枚举窗口（含最小化），支持按应用名/标题查询 |
| `desktop_apps` | 列出可启动的桌面应用（XDG `.desktop`），包含运行状态与窗口 ID |
| `desktop_state` | 获取当前屏幕状态；支持局部 `zoom_*` / `crop_*`，按需返回 `ocr` / `marks` / `ui_elements` / `clipboard` |
| `desktop_action` | 执行单步动作：`click`、`type`、`key`、`scroll`、`move`、`drag`、`stroke`、`activate`、`launch`、`click_text`、`click_near`、`wait_for_text` 等 |
| `desktop_sequence` | 一次提交 1~20 个连续动作，推荐用于「唤出应用 → 输入 → 提交」等确定性流程 |

### 常用语义动作示例

```json
{
  "steps": [
    { "type": "activate", "app": "wechat" },
    { "type": "click_text", "text": "文件传输助手" },
    { "type": "type", "text": "你好" },
    { "type": "key", "key": "enter" },
    { "type": "wait_for_change" }
  ],
  "step_delay_ms": 120
}
```

- 无文字开关/图标可贴近标签定位：`{"type":"click_near","anchor":"无限配额","direction":"right","kind":"control"}`
- 指针轨迹与画布绘制：`move` 平滑移动光标；`drag` 支持 `points` 途经点、`curve: "smooth"` 与 `duration_ms`；`stroke` 按 `points` 路径按下左键→移动→释放，例如 `{"type":"stroke","points":[{"x":200,"y":200},{"x":400,"y":260},{"x":600,"y":200}],"curve":"smooth","duration_ms":800}`。
- 关键提交步骤可加 `expect_change: true`，若点击未命中会自动中止，避免误操作。
- 点击返回 `unchanged` 且带 `nearby_targets` 时，下一轮直接用对应 `mark_id` 点击。

### 常用 MCP 启动参数

| Flag | 默认值 | 说明 |
|---|---|---|
| `-coord-scale` | `grid_1000` | 坐标体系：`grid_1000` / `pixel` / `normalized_1` |
| `-max-dim` | `1024` | 返回截图长边上限（兼顾 2K 小字清晰度与图片 token） |
| `-jpeg-quality` | `75` | JPEG 压缩质量 |
| `-takeover-thresh` | `60` | 序列执行/等待期间用户移动鼠标超阈值即柔和让权（`user_takeover`，`0` 关闭） |
| `-ocr-min-score` | `0.60` | OCR 识别框最低置信度阈值 |
| `-no-ocr` / `-no-ui-det` / `-no-a11y` | `false` | 按需关闭 OCR / 图标检测 / 无障碍树 |
| `-enable-a11y` | `false` | 启动时开启 `org.a11y.Status.IsEnabled=true`（让 Chrome/Electron 暴露网页 DOM 无障碍树） |
| `-ocr-cuda` | `true` | 优先 CUDA，不可用时自动静默回退 CPU |
| `-ocr-model-dir` | `~/.cache/computer-use/ocr` | 内嵌模型目录（可用 `CU_OCR_MODEL_DIR` 覆盖） |
| `-hotkey` | `super+f12` | 全局急停热键 |
| `-log-dir` | 空 | 指定后记录 MCP 调用到 `session.jsonl` |

完整参数、工具入参与返回字段见 [MCP 参数与工具参考](./docs/dev/reference.md)。

## 独立 VLM 模式

配置 `CU_BASE_URL`、`CU_API_KEY`、`CU_MODEL`、`CU_COORD_SCALE` 后执行 `./bin/computer-use run "<任务>"`，即可用云端 OpenAI 兼容多模态模型驱动本地桌面。支持阿里云百炼、Gemini、OpenRouter、vLLM / llama.cpp 本地服务等，示例与参数见 [配置与参数](./docs/user/configuration.md)。

## 安全护栏与急停

运行期间提供硬急停、柔和接管与规则门控三层保护：

- **硬急停（<30ms 中止并释放按键）**：全局热键默认 **`Super+F12`**、鼠标甩至主屏左上角 **`(0..5, 0..5)`** 或终端 **`Ctrl+C`**；MCP 模式下触发后进入永久熔断态，需人工重启/重连恢复。
- **物理鼠标接管让权**：序列执行/等待期间人手拖动鼠标超过 `60 px`，自动中止剩余步骤并返回 `user_takeover`（不锁死会话）。
- **规则门控与防过期**：黑名单热键永久拦截；顶部危险区与破坏性按钮关键词（如「彻底删除」「确认支付」）默认需人工确认；`mark_id` 点击前校验 `16×16` 局部指纹防止页面变化后误点（`stale_target`）。

详见 [安全与急停](./docs/user/safety.md)。

## 本地预览文档

```bash
cd docs
pnpm install
pnpm run dev
```

## 开发与 CI

- push / PR 自动运行 CI：`go vet`、`go test -race`、CGO/静态构建、Arch 打包与 VitePress 构建。
- 推送 `v*` tag 自动生成 Draft Release（含二进制、Arch 包与 SHA256 校验和）。
- 文档站点由 `.github/workflows/deploy-docs.yml` 自动部署到 GitHub Pages。
