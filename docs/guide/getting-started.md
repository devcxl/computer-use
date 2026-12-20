# 快速开始与使用指南

`computer-use` 是一个面向 Linux X11 桌面（已在 Manjaro + Xfce + X11 验证）的轻量级 GUI 自动化工具：截图与窗口状态采集 → 云端 VLM 决策 → 安全门控 → XTEST/剪贴板注入 → 双阶段帧差校验。

## 1. 环境准备

### 系统要求

- **操作系统**：Linux（X11 图形会话，推荐 Xfce 等遵循 EWMH 规范的窗口管理器）
- **Go 工具链**：Go 1.22+（编译阶段需要；编译出的二进制运行期零依赖）
- **系统剪贴板工具**：`xsel`（用于中文与多行文本粘贴注入）

在 Manjaro / Arch Linux 上安装系统依赖：

```bash
sudo pacman -S xsel xorg-xrandr
```

> 可选：如需在 Xfce 下运行 M1 冒烟测试，需已安装 `xfce4-terminal`（若未安装会自动回退至 `xterm`）。

## 2. 编译与测试

克隆仓库后，在项目根目录执行：

```bash
# 运行离线单元测试（包含并发竞态检测，不操作桌面）
go test -race ./...

# 静态检查
go vet ./...

# 编译零 CGO 静态单二进制
CGO_ENABLED=0 go build -o bin/computer-use ./cmd/computer-use
```

编译完成后即可得到独立可执行文件 `bin/computer-use`。

## 3. 分阶段使用流程

推荐按 **M0 探针 → M1 冒烟 → 云端 VLM 实战** 顺序验证。

### 第一步：M0 环境探针（只读验证）

`probe` 子命令不会移动鼠标或敲击键盘，仅验证主屏识别、截屏缩放、活动窗口查询及 `xsel` 剪贴板读写恢复：

```bash
./bin/computer-use probe -out probe.jpg
```

正常输出示例：

```text
Monitor : eDP-1 1920x1080+0+0 (primary=true)
Cursor  : (842, 415)
Window  : id=0x3a00003 wm_class="Xfce4-terminal" title="devcxl@manjaro: ~"
Capture : probe.jpg (1280x720, 94218 bytes, capture=24ms encode=18ms)
Clipboard: xsel round-trip OK (prior text restored=true)
```

常用参数：

- `-display :0`：显式指定 X11 Display（默认读取 `$DISPLAY`）
- `-out probe.jpg`：截图输出路径
- `-max-dim 1280`：缩放后长边像素上限
- `-format jpeg|png`：输出格式（默认 `jpeg`）
- `-skip-clipboard`：跳过剪贴板测试

### 第二步：M1 端到端冒烟（输入与帧差校验）

`smoke` 子命令使用内置的固定脚本（无需云端 API Key），会自动以独立进程启动一个新的 `xfce4-terminal`，等待该新窗口聚焦，粘贴执行 `echo hi && echo "你好 computer-use"` 并回车，验证终端 `Ctrl+Shift+V` 特判、中文粘贴、剪贴板恢复、双阶段帧差判定与 JSONL 落盘：

```bash
# 运行冒烟（完成后自动关闭测试终端）
./bin/computer-use smoke

# 若想保留终端窗口肉眼查看结果：
./bin/computer-use smoke -keep-terminal
```

运行结束后会打印结构化报告（`stop_reason` 应为 `"done"`），并在 `./sessions/smoke-<timestamp>/` 下生成审计日志与截图。

### 第三步：运行云端 VLM 自动化任务

配置好云端 OpenAI 兼容端点后（详见[配置指南](./configuration)），即可直接下达自然语言桌面任务：

```bash
export CU_BASE_URL="https://dashscope.aliyuncs.com/compatible-mode/v1"
export CU_API_KEY="sk-your-key"
export CU_MODEL="qwen-vl-max"
export CU_COORD_SCALE="grid_1000"

./bin/computer-use run "打开系统设置并查看显示分辨率"
```

> 建议在执行期间保持运行 `computer-use` 的终端窗口可见（或位于屏幕一侧），以便随时查看每步决策日志及响应高风险区域确认提示。

## 4. 会话审计日志与回放

每次 `smoke` 或 `run` 执行都会在 `./sessions/<prefix>-<timestamp>/` 目录（权限 `0700`）生成以下文件（权限 `0600`）：

- `session.jsonl`：每步一行 JSON，包含时间戳、活动窗口信息、模型决策的 `Action`、安全门控结论、双阶段校验结果（`changed` / `unchanged` / `still_changing` / `blocked`）、像素差异占比、VLM 耗时与 Token 用量。
- `step_001_pre.jpg`, `step_002_pre.jpg` ...：每步执行前发送给模型的缩放截图，便于回放排查定位偏差或优化提示词。

## 5. 常见问题排查

### `connect x11: ...` 无法连接 X Server
- 确认当前处于 X11 会话（`echo $XDG_SESSION_TYPE` 应为 `x11`，暂不支持 Wayland）。
- 若从 SSH 或后台非交互 shell 启动，请显式传入 `-display :0` 或导出 `DISPLAY=:0`。

### 中文粘贴失败或终端出现 `^V`
- 确认 `xsel` 已安装且可执行（`which xsel`）。
- 若使用了小众终端模拟器，检查 `probe` 输出的 `wm_class` 是否包含 `terminal` 或在终端白名单中（详见 [internal/input/text.go](https://github.com/devcxl/computer-use/blob/main/internal/input/text.go)）。

### 模型点击位置总是系统性偏移
- 90% 的情况是 `CU_COORD_SCALE` 与模型原生输出坐标标尺不匹配，请参考[配置指南 · 坐标标尺选型](./configuration#坐标标尺-cu_coord_scale)进行调整。
