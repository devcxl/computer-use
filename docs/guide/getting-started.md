# 快速开始与使用指南

`computer-use` 是一个面向 Linux X11 桌面（已在 Manjaro + Xfce + X11 验证）的轻量级 GUI 自动化工具与标准 **stdio MCP Server**：支持以 **MCP 模式**供外部 Agent（Claude Code、Cursor、OpenCode、Antigravity 等）调用，也支持 `run` 模式独立驱动云端 OpenAI 兼容 VLM。

## 1. 环境准备

### 系统要求

- **操作系统**：Linux（X11 图形会话，推荐 Xfce 等遵循 EWMH 规范的窗口管理器）
- **Go 工具链**：与 `go.mod` 匹配的版本（仅源码编译阶段需要；直接下载 Release 二进制或 Arch 包则无需安装 Go）
- **运行期依赖**：
  - `xsel`：用于中文/多行文本粘贴注入与可选剪贴板读取
  - `xorg-xrandr`：多屏环境下识别主屏偏移与分辨率
  - `onnxruntime`（推荐，用于进程内嵌 PP-OCRv4 中文 OCR 与 OmniParser 图标/开关检测；Arch/Manjaro 安装 `onnxruntime` 或 `onnxruntime-cuda` 均可）

在 Manjaro / Arch Linux 上安装系统依赖：

```bash
# onnxruntime-cpu 可替换为 onnxruntime-cuda（有 NVIDIA GPU 时）
sudo pacman -S xsel xorg-xrandr onnxruntime-cpu
```

> 可选：如需运行 M1 冒烟测试，建议安装 `xfce4-terminal`（未安装时会自动回退至 `xterm`）。

## 2. 安装或编译

### 方式 A：直接安装 GitHub Release 产物

从 Releases 下载对应产物：
- **Arch / Manjaro**：`sudo pacman -U computer-use-<ver>-1-x86_64.pkg.tar.zst`
- **Linux amd64 默认版（含内嵌 ONNX）**：`computer-use_v<ver>_linux_amd64`
- **静态便携版（零 CGO，不含内嵌 ONNX）**：`computer-use_v<ver>_linux_amd64_static`

### 方式 B：从源码编译与测试

```bash
# 运行离线单元测试（含并发竞态检测，不操作桌面）
go test -race ./...
go vet ./...

# 默认编译（启用内嵌 ONNX OCR 与 OmniParser 图标检测）
go build -o bin/computer-use ./cmd/computer-use

# 如不需要内嵌 ONNX，可编译零 CGO 静态单二进制
CGO_ENABLED=0 go build -o bin/computer-use ./cmd/computer-use
```

## 3. 分阶段上手流程

推荐按 **环境探针 → 初始化内嵌模型 → 冒烟测试 → MCP / 云端 VLM 实战** 顺序验证。

### 第一步：M0 环境探针（只读验证）

`probe` 子命令不会移动鼠标或敲击键盘，仅验证主屏识别、MIT-SHM 截屏缩放、活动窗口查询及 `xsel` 剪贴板读写恢复：

```bash
./bin/computer-use probe -out probe.jpg
```

正常输出示例：

```text
Monitor : DP-2 2560x1440+0+0 (primary=true)
Cursor  : (842, 415)
Window  : id=0x3a00003 wm_class="Xfce4-terminal" title="devcxl@manjaro: ~"
Capture : probe.jpg (1280x720, 94218 bytes, capture=20ms encode=18ms)
Clipboard: xsel round-trip OK (prior text restored=true)
```

### 第二步：一次性初始化内嵌 AI 模型（推荐）

执行一次 `ocr-init`，自动从 ModelScope / `hf-mirror` / HuggingFace 拉取：
- 飞桨 **PP-OCRv4** 中文检测+识别模型（`det.onnx` 4.5 MB + `rec.onnx` 10.4 MB + `dict.txt` 26 KB）
- **OmniParser `icon_detect.onnx`** 图标/按钮/开关检测模型（11.6 MB）

模型默认缓存在 `~/.cache/computer-use/ocr/`（遵循 `XDG_CACHE_HOME`），下载完成后 `computer-use mcp` 会**零配置自动启用**：

```bash
# 下载全部内嵌模型（如只需 OCR 可加 -skip-ui）
./bin/computer-use ocr-init

# 可选：本地验证中文 OCR、图标检测与 AT-SPI2 无障碍树
./bin/computer-use ocr-probe probe.jpg
./bin/computer-use ui-probe -out marked.png probe.jpg
./bin/computer-use a11y-probe
```

### 第三步：M1 端到端冒烟（输入与帧差校验）

`smoke` 子命令使用内置固定脚本（无需 API Key），会启动独立 `xfce4-terminal`，验证终端 `Ctrl+Shift+V` 特判、中文粘贴、双阶段帧差判定与日志落盘：

```bash
./bin/computer-use smoke -keep-terminal
```

### 第四步：接入 MCP（推荐）或独立运行云端 VLM

**MCP 模式（供外部 Agent 协同操作桌面，零参数即启用推荐默认配置）**：

```bash
./bin/computer-use mcp
```

详细客户端配置（Claude Code / Cursor / OpenCode / Antigravity）与工具说明见 [MCP 模式接入指南](./mcp)。

**独立 `run` 模式（直连云端 OpenAI 兼容 VLM）**：

```bash
export CU_BASE_URL="https://dashscope.aliyuncs.com/compatible-mode/v1"
export CU_API_KEY="sk-your-key"
export CU_MODEL="qwen-vl-max"
export CU_COORD_SCALE="grid_1000"

./bin/computer-use run "打开系统设置并查看显示分辨率"
```

## 4. 会话审计日志与回放

`smoke`、`run`（以及传入 `-log-dir` 的 `mcp`）会在日志目录（权限 `0700`）生成以下文件（权限 `0600`）：

- `session.jsonl`：每步一行 JSON，包含时间戳、活动窗口信息、动作与定位结果、安全门控结论、双阶段校验结果、耗时等；
- `step_001_pre.jpg` ...（`run`/`smoke`）或 `mcp_0001_state.jpg` ...（`mcp -image-mode file`）：便于离线回放排查。

## 5. 常见问题排查

### `connect x11: ...` 无法连接 X Server
- 确认当前处于 X11 会话（`echo $XDG_SESSION_TYPE` 应为 `x11`，暂不支持 Wayland）。
- 从非交互环境或 MCP 客户端启动时，确保传入 `DISPLAY=:0` 环境变量或 `-display :0`。

### `libonnxruntime.so: cannot open shared object file`
- 安装系统包 `sudo pacman -S onnxruntime`（或使用无 OCR 的静态构建版 `CGO_ENABLED=0`）。
- 若机器无可用 CUDA 或 cuDNN 版本不匹配，程序会自动静默回退至 CPU 推理，无需手动干预。

### `a11y-probe` 显示 `IsEnabled=false` 且 Chrome 返回 0 个控件
- GTK / Qt 原生应用默认支持 AT-SPI2；Chromium / Electron 默认在 `org.a11y.Status.IsEnabled=false` 时不暴露网页 DOM 无障碍树。
- 如需对 Chrome 启用 `aria-label` 与表单开关状态读取，可在 MCP 启动参数追加 `-enable-a11y`（或在 Xfce 系统设置中开启「辅助技术」）；不开启时 OCR + OmniParser 图标检测与 `click_near` 仍可正常工作。

### 中文粘贴失败或终端出现 `^V`
- 确认 `xsel` 已安装（`which xsel`）。
- 若使用小众终端模拟器，检查 `probe` 输出的 `wm_class` 是否包含 `terminal` 或在 [internal/input/text.go](https://github.com/devcxl/computer-use/blob/main/internal/input/text.go) 白名单内。

### 模型点击位置系统性偏移
- 确认 `CU_COORD_SCALE` / `-coord-scale` 与所用模型习惯一致（推荐 `grid_1000`），详见 [配置指南](./configuration#3-坐标标尺-cu_coord_scale)。
