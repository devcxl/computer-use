# 架构与实现原理

`computer-use` 采用单二进制、零 CGO、高度解耦的 Go 架构，仅引入 `github.com/jezek/xgb` 与 `golang.org/x/image` 两个外部模块，其余全部由 Go 标准库实现。

## 1. 总体数据流

```text
Capture (xgb 单屏截屏 + JPEG 缩放) + Window (EWMH 焦点 / WM_CLASS / 光标)
        │
        ▼
VisionClient (云端 OpenAI 兼容 HTTP + 最近 10 步滑动窗口轨迹)
        │
        ▼
Action 解析与规范化 (ExtractJSONObject + coord_scale 换算 + Canonical 键名校验)
        │
        ▼
SafetyGate (黑名单热键 / 危险区域终端确认 / Fail-safe)
        │
        ▼
执行层: InputBackend (xgb/xtest)  |  TextInjector (xsel 剪贴板 + 终端特判)
        │
        ▼
Waiter 双阶段帧差校验 (画面稳定等待 → pre/post 生效判定) ──▶ JSONL 审计落盘
```

后台同时运行一条独立的 `WatchEmergencyStop` 协程，与主循环共享 `context.WithCancelCause`，任意急停条件触发即瞬时取消整条链路。

## 2. 目录与模块划分

```text
computer-use/
├── cmd/computer-use/main.go      # CLI 入口（probe / smoke / run）
├── internal/
│   ├── x11/
│   │   ├── conn.go               # 单一 xgb.Conn、RandR 主屏检测、EWMH Atom 与键码表
│   │   ├── capture.go            # xproto.GetImage 单屏截屏、BiLinear 缩放与 JPEG/PNG 编码
│   │   ├── window.go             # _NET_ACTIVE_WINDOW / _NET_WM_NAME / WM_CLASS / 光标查询
│   │   ├── xtest.go              # InputBackend 的 XTEST 实现（defer 防卡键）
│   │   └── hotkey.go             # QueryKeymap + QueryPointer 30ms 双保险急停监控
│   ├── input/
│   │   ├── backend.go            # InputBackend 与 TextInjector 协议解耦
│   │   ├── keys.go               # Canonical 键名规范、别名归一化与 keysym 映射
│   │   └── text.go               # xsel 剪贴板异步保护 + 终端 Ctrl+Shift+V 特判
│   ├── action/
│   │   └── action.go             # Action 模型、容错 JSON 提取、坐标换算与签名
│   ├── vision/
│   │   ├── client.go             # VisionClient 接口、轨迹结构与 ScriptedClient
│   │   └── openai.go             # net/http 云端 OpenAI 兼容适配器
│   └── runtime/
│       ├── waiter.go             # 双阶段帧差检测算法（支持大屏 2x2 步长加速）
│       ├── safety.go             # 规则门控与持久化单协程终端确认
│       └── runner.go             # 主循环、防死循环状态机与 JSONL 落盘
└── docs/                         # VitePress 文档站点
```

## 3. 核心工程设计亮点

### 底层输入与文本注入解耦

- `InputBackend` 仅负责原子鼠键事件（`Move`/`MouseDown`/`MouseUp`/`Click`/`Drag`/`Scroll`/`Key`），不包含任何剪贴板或文本逻辑。
- `TextInjector` 组合 `xsel -b` 与 `InputBackend.Key`：
  1. 备份用户原剪贴板文本；
  2. 写入待输入内容，等待 `30ms`；
  3. 根据当前活动窗口的 `WM_CLASS` 自动选择粘贴热键——命中终端模拟器（`xfce4-terminal`, `alacritty`, `kitty`, `xterm`, `konsole`, `gnome-terminal` 等）发送 `ctrl+shift+v`，其余 GUI 窗口发送 `ctrl+v`；
  4. 等待 `180ms` 确保目标应用完成 X11 异步 Selection 拉取，最后在 `defer` 中恢复用户原剪贴板。

### 双阶段帧差校验（不把动画误判为无变化）

传统“等待画面不变、超时判无变化”的策略在终端刷屏、网页 GIF 或闪烁光标下极易误判。`Waiter` 将校验严格拆分为两阶段：

- **阶段 A（画面稳定等待）**：动作后等待初始响应窗口（普通 200ms，回车/双击 400ms），随后每 100ms 采样对比相邻两帧 `DiffRatio`（忽略光标周围 32×32 像素区域，高清屏自动启用 2×2 降采样提速 4 倍）。连续 2 次变化占比 `< 0.1%` 视为稳定；超过 `2s` 仍在变化则直接结束等待并标记为 `still_changing`。
- **阶段 B（动作生效判定）**：若已稳定，将最终帧 `postFrame` 与执行前 `preFrame` 对比，并结合活动窗口 `ID`/`Title` 是否变更，输出精确的 `changed` 或 `unchanged`。

### Canonical 键名规范

模型输出常混用 `Return`/`Enter`、`Escape`/`Esc`、`Cmd`/`Meta`/`Super`、`Shift+Ctrl+V` 等不同写法。`internal/input/keys.go` 在解析阶段统一将键名归一化为小写标准名并按固定修饰键顺序（`ctrl` → `shift` → `alt` → `super`）排序，确保：

- `XTestBackend` 查 `GetKeyboardMapping` 映射表精准无误（支持左右修饰键自动回退）；
- `SafetyGate` 黑名单拦截不会被大小写或修饰键顺序绕过；
- `Runner` 动作签名去重稳定一致。

## 4. 扩展与演进路线

- **单显示器约束**：当前聚焦主屏（通过 `xgb/randr` 获取偏移与尺寸），规避多屏异构包围盒黑区误差。
- **按需扩展 `UinputBackend`（M5）**：由于 `InputBackend` 已与上层完全解耦，仅在实测遇到屏蔽 XTEST 合成事件的目标应用或未来迁移 Wayland 时，实现一个 `uinput.go` 即可无缝切换，无需改动任何业务与文本注入代码。
- 完整的设计取舍与里程碑记录可参阅仓库根目录的 [DESIGN.md](https://github.com/devcxl/computer-use/blob/main/DESIGN.md)。
