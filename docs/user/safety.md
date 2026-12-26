# 安全与急停

`computer-use` 不信任大模型自报的置信度，而是通过 **硬急停（<30ms）+ 柔和物理接管让权 + 局部防过期校验 + 确定性规则门控** 四层机制保障单机桌面操作安全。

## 1. 双保险全局急停（< 30ms 响应）

独立后台协程每 `30ms` 轮询物理键盘与指针状态，任一急停条件触发均瞬间打断正在执行的点击、拖拽、等待或云端请求：

1. **独立急停热键（默认 `Super+F12`）**
   - 弃用桌面高频且 Agent 自身会用到的 `Esc`。
   - 底层通过 `xproto.QueryKeymap` 轮询物理按键位图，**无需 root 或 `input` 组权限**，且能穿透 X11 右键菜单展开或全屏应用的 Keyboard Grab。
   - 左右两侧修饰键（`Super_L` / `Super_R`）均可触发，且自动被加入 `BlockedCombos` 防止 Agent 自我误触。
2. **鼠标左上角 Fail-safe**
   - 将鼠标指针甩至主屏左上角 **`(0..5, 0..5)`** 像素区域，立即触发急停（后台轮询 + 每步前置双兜底）。
3. **信号中断**
   - 终端 `Ctrl+C`（`SIGINT` / `SIGTERM`）平滑取消并清理资源。

### `run` / `smoke` 与 `mcp` 模式的急停行为差异

| 模式 | 触发急停后的行为 | 如何恢复 |
|---|---|---|
| `run` / `smoke` | 立即取消 `context`、释放按键并退出进程 | 重新执行命令 |
| `mcp` | **永久熔断（Latch）但进程不退出**（防止部分 MCP 客户端自动重启后继续乱点）；所有后续写操作立即返回 `status: "halted"`（`isError: true`），刻意不提供解锁工具 | 由人工手动重启或重连 MCP Server |

### 防卡键与防按键粘连

在 `XTestBackend` 执行组合键（`Key`）与拖拽（`Drag`）时，所有已按下的修饰键和鼠标按键均通过 `defer` 保证逆序释放。即使在按键按住的瞬间触发急停，也不会出现 `Ctrl`/`Shift` 或鼠标左键卡死。

## 2. 用户物理鼠标接管（柔和让权）

相比把鼠标甩到 `(0, 0)` 触发永久熔断，日常交互中人手可能只是临时想接管鼠标修正一下位置：

- 在 `desktop_sequence` 的每步之间，以及 `wait_for_text` / `wait_for_change` / `expect_change` 等待期间，服务端会比对当前真实光标与上一步动作结束后的光标坐标；
- 若偏移超过 **`-takeover-thresh`**（默认 **`60 px`**，传 `0` 关闭），立即中止当前序列剩余步骤并返回 **`status: "user_takeover"`**；
- **不触发永久 `halted` 锁**——人工操作完成后，Agent 重新观察即可平滑继续。

## 3. 确定性规则门控（`SafetyGate`）

**所有动作**（包括 `click_text`、`click_near`、`mark_id` 解析出的最终屏幕坐标，以及解析后实际命中的 OCR/AT-SPI 标签或缓存 `mark_id` 标签）在真正注入 XTEST 前都强制经过 `SafetyGate` 审查，绝不绕过：

### 3.1 黑名单组合键（永久拦截，无法确认绕过）

默认拒绝以下高危系统组合键（解析层会归一化大小写、别名与修饰键顺序，例如 `F4+Alt` 同样被拦住）：

- `ctrl+alt+delete`
- `ctrl+alt+backspace`
- `alt+f4`
- `super+l`
- `ctrl+alt+l`
- 以及当前配置的急停热键（默认 `super+f12`）

### 3.2 危险区域确认

- 默认将主屏顶部 `y ∈ [0.0, 0.032]`（Xfce 顶部系统面板与窗口关闭按钮带）设为危险区域。
- `click` / `double_click` / `right_click` / `drag` / `stroke` 落入危险区域（含拖拽/绘制路径上的任一途经点）时：
  - **`run` / `smoke`**：在运行终端内阻塞提示 `[y/N]`（`30s` 超时自动拒绝），**不弹 GUI 弹窗抢焦点**；
  - **`mcp`**：返回 `status: "needs_confirmation"`，引导 Agent 征得人类明确确认后再携带 `confirm_danger_zone: true` 重试；
  - **严格无人值守模式**：启动时传入 `-auto-deny-high` 彻底拦截，即使传 `confirm_danger_zone: true` 也不放行。

### 3.3 键盘焦点守卫

- `type` / `key` 动作可带 `window_id`；执行前若当前活动窗口不是该窗口，直接返回 `focus_mismatch` 并放弃输入，避免把文字打进错误的聊天窗口或编辑器。
- `launch` 只解析并启动本机 XDG `.desktop` 桌面入口，不接受任意 shell 命令。

### 3.4 破坏性语义按钮关键词确认（0 ms 规则护栏）

当 `click_text` 命中的 OCR/AT-SPI 文本、`click_near` 选中的控件标签，或 `mark_id` 缓存的目标标签包含以下高危破坏性关键词时，同样触发 `needs_confirmation`（或 `-auto-deny-high` 直接 `blocked`）。标签与关键词统一做全角转半角、空白折叠与小写归一化，避免 `ｄｅｌｅｔｅ　ａｃｃｏｕｎｔ` 或多余空格绕过：

- 中文：`彻底删除`、`永久删除`、`确认删除`、`删除账号`、`注销账号`、`注销账户`、`清空全部`、`确认支付`、`立即付款`、`确认转账`
- 英文：`delete account`、`permanently delete`、`format disk`、`factory reset`

## 4. `mark_id` 局部防过期校验（`stale_target`）

防止模型思考的数秒间隔内突然弹出对话框或页面滚动导致 `mark_id` 误点新界面：

- 缓存 `mark_id` 时记录当时活动窗口 `window_id` 与目标中心 `32×32` 区域缩略图（`16×16` RGB 指纹）；
- 点击 `mark_id` 前 `<1 ms` 校验：若活动窗口切换或目标局部像素差异 `> 22%`，**拒绝执行点击**并返回 `status: "stale_target"` + 最新 `nearby_targets` 与截图；
- 顶部状态栏时钟跳动或别处光标闪烁不会误触。

## 5. 防死循环与安全纠偏

- **不盲目偏移乱点**：点击返回 `unchanged` 时，服务端不会擅自尝试周边像素（避免在工具栏上误点「删除」），而是安全扫描周边控件返回 `nearby_targets`（带 `mark_id`）交由模型确认；
- **序列步级断言**：关键提交/跳转步可加 `expect_change: true`，未生效立即停步，避免后续 `type`/`enter` 在错误页面盲打；
- **软循环保护**：
  - `mcp` 模式连续 2 次 `unchanged` 返回纠偏 `hint`，连续 4 次相同无效动作触发 `loop_guard`；
  - `run` 模式连续 3 次 `unchanged` 或连续 3 次安全 `blocked` 自动中止，另有 `-max-steps 30` 兜底。

## 6. 本地隐私与文件权限

- 会话日志目录：`0700`（仅当前用户可访问）；
- `session.jsonl` 与截图文件：`0600`（仅当前用户可读写）；
- 审计日志中的 `type` 输入文本与 `include_clipboard` 返回内容会脱敏为 `[REDACTED]`；`session.jsonl` 超过 10 MiB 自动轮转为 `session.jsonl.1`；
- `desktop_state` 默认 `include_clipboard: false`，避免无意把剪贴板中的密码/密钥送进模型上下文；
- `CU_API_KEY` 绝不写入任何日志、错误输出或报告文件；
- `run` 模式开启剪贴板保护时，xsel 只能恢复文本剪贴板；非文本内容无法保留（会在注入后清理文本剪贴板）。
