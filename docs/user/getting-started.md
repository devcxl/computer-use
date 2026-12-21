# 快速开始

`computer-use` 让 AI 能像人一样操作你的 Linux 桌面：打开应用、点击按钮、输入文字、切换窗口。它本身不聊天，而是给 Claude Code、OpenCode、Cursor 这类 AI 工具加上「眼睛和手」；也可以在命令行里直接接上云端大模型执行任务。

> 适合谁：使用 **Manjaro / Arch + Xfce 等 X11 桌面**，想让 AI 帮自己操作电脑的人。
> 暂不支持 Wayland（可用 `echo $XDG_SESSION_TYPE` 确认，输出 `x11` 即可）。

## 我需要准备什么

| 需要 | 说明 |
|---|---|
| X11 桌面会话 | 不支持 Wayland |
| 一个支持 MCP 的 AI 客户端 | 如 Claude Code、OpenCode、Cursor、Antigravity；或准备一个 OpenAI 兼容的 API Key 走命令行模式 |
| 三个系统小工具 | `xsel`、`xorg-xrandr`、`onnxruntime-cpu`（有 NVIDIA 显卡可换 `onnxruntime-cuda`） |

安装系统依赖（Arch / Manjaro）：

```bash
sudo pacman -S xsel xorg-xrandr onnxruntime-cpu
```

## 三步开始

### 第 1 步：安装

从 [GitHub Releases](https://github.com/devcxl/computer-use/releases) 下载并安装：

```bash
# Arch / Manjaro 推荐：直接安装安装包
sudo pacman -U computer-use-<ver>-1-x86_64.pkg.tar.zst
```

也可以下载单个二进制文件 `computer-use_v<ver>_linux_amd64`，放到任意目录并确保有执行权限即可，无需安装 Go。

<details>
<summary>我想从源码编译</summary>

```bash
go test -race ./...
go build -trimpath -o bin/computer-use ./cmd/computer-use
# 不需要本地 OCR / 图标检测时可构建静态版：
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/computer-use ./cmd/computer-use
```

</details>

### 第 2 步：下载本地识别模型（推荐，只需一次）

模型让工具能「看懂」屏幕上的中文文字和按钮图标，大约 27 MB，下载后自动启用：

```bash
computer-use ocr-init
```

模型保存在 `~/.cache/computer-use/ocr/`。跳过这一步也能用，只是找文字和图标会慢一些、准一些的差别。

### 第 3 步：在你的 AI 客户端里登记它

在客户端的 MCP 配置中加入下面这段（把路径换成你实际的 `computer-use` 位置）：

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

使用 Claude Code 可以一行命令搞定：

```bash
claude mcp add computer-use -e DISPLAY=:0 -- computer-use mcp
```

重启 AI 客户端后，直接对它说：

> 用 computer-use 打开系统设置，看看当前显示分辨率是多少。

## 先记住：怎么喊停

AI 操作桌面时，你随时可以接管或中止：

| 操作 | 效果 |
|---|---|
| 按 **`Super + F12`** | 立刻停止所有动作（默认急停热键） |
| 把鼠标甩到屏幕**左上角** | 立刻停止所有动作 |
| 在终端按 `Ctrl + C` | 停止命令行模式 |
| 直接移动鼠标 | 序列执行中会柔和让权（`user_takeover`），不会锁死 |

- 在 **MCP 模式**下触发急停后，服务会进入熔断状态，需要重启或重连 MCP 服务才能恢复（这是为了防止客户端自动重启后继续乱点）。
- 删除、支付等危险按钮会先征求确认；系统顶部面板区域默认也需要确认。
- 详见 [安全与急停](./safety)。

## 另一种用法：不用 AI 客户端，直接命令行执行

准备一个 OpenAI 兼容的多模态模型 API（阿里云百炼、Gemini、OpenRouter、本地 vLLM / llama.cpp 都行）：

```bash
export CU_BASE_URL="https://dashscope.aliyuncs.com/compatible-mode/v1"
export CU_API_KEY="sk-your-key"
export CU_MODEL="qwen-vl-max"
export CU_COORD_SCALE="grid_1000"

computer-use run "打开系统设置并查看显示分辨率"
```

更多模型端点配置见 [配置指南](./configuration)。

## 验证是否装好（可选）

```bash
# 只读检查：截图、窗口、剪贴板是否正常，不会动鼠标键盘
computer-use probe -out probe.jpg

# 端到端冒烟：自动开一个终端做中英文粘贴测试，不需要 API Key
computer-use smoke -keep-terminal
```

正常输出示例：

```text
Monitor : DP-2 2560x1440+0+0 (primary=true)
Cursor  : (842, 415)
Window  : id=0x3a00003 wm_class="Xfce4-terminal" title="devcxl@manjaro: ~"
Capture : probe.jpg (1280x720, 94218 bytes, capture=20ms encode=18ms)
Clipboard: xsel round-trip OK (prior text restored=true)
```

运行 `smoke`、`run` 或带 `-log-dir` 的 `mcp` 时，会在日志目录生成 `session.jsonl` 和每步截图，方便回放排查（目录权限 `0700`，文件权限 `0600`）。

## 遇到问题

### 提示 `connect x11` 或连不上 X Server
- 确认是 X11 会话：`echo $XDG_SESSION_TYPE` 应为 `x11`，暂不支持 Wayland。
- 从非交互环境或 MCP 客户端启动时，确保传入 `DISPLAY=:0` 或 `-display :0`。

### 提示找不到 `libonnxruntime.so`
- 安装系统包 `sudo pacman -S onnxruntime`，或改用无 OCR 的静态构建版（`CGO_ENABLED=0`）。
- 没有可用 CUDA 或 cuDNN 版本不匹配时会自动回退 CPU，无需手动处理。

### 中文粘贴失败或终端出现 `^V`
- 确认已安装 `xsel`（`which xsel`）。
- 小众终端模拟器可能需要把它的 `wm_class` 加入终端白名单，见 [internal/input/text.go](https://github.com/devcxl/computer-use/blob/main/internal/input/text.go)。

### Chrome / Electron 读不到按钮和开关状态
- 这类应用默认不暴露网页无障碍树。启动 MCP 时加 `-enable-a11y`，或在 Xfce 设置里打开「辅助技术」。
- 不开启也不影响 OCR 和图标检测，仍可正常使用 `click_text` / `click_near`。

### AI 点击的位置总是偏一点
- 确认坐标标尺和模型习惯一致（推荐 `grid_1000`），见 [配置与参数](./configuration#2-坐标标尺-cu_coord_scale)。

### 还是看不懂文档里的词？
- 看 [名词解释](./glossary)，用大白话解释 MCP、OCR、AT-SPI2 等概念。

## 接下来看什么

- 想让 AI 更稳、更准：[日常使用与示例](./usage)
- 完整的客户端配置：[接入 AI 客户端（MCP）](./mcp)
- 修改参数、换模型：[配置与参数](./configuration)
- 想了解实现原理：[架构与原理](../dev/architecture)
