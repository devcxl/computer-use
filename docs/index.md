---
layout: home

hero:
  name: "computer-use"
  text: "轻量级 Linux X11 桌面自动化"
  tagline: 纯 Go 零 CGO 单二进制 · 原生 X11 XTEST 注入 · 云端 OpenAI 兼容 VLM 闭环
  actions:
    - theme: brand
      text: 快速开始
      link: /guide/getting-started
    - theme: alt
      text: MCP 外部 Agent 接入
      link: /guide/mcp
    - theme: alt
      text: 配置指南
      link: /guide/configuration
    - theme: alt
      text: 架构设计
      link: /guide/architecture

features:
  - title: 零运行时单二进制
    details: 纯 Go 编译（CGO_ENABLED=0），无需 Python 虚拟环境或重型视觉库，单文件即可在 Manjaro / Xfce / X11 桌面直接运行。
  - title: 原生 X11 + 终端特判
    details: 通过纯 Go xgb 直连 X Server，毫秒级截屏、窗口查询与 XTEST 鼠键注入；内置 xsel 剪贴板保护与终端 Ctrl+Shift+V 自动切换。
  - title: 双阶段帧差校验
    details: 严格拆分「画面稳定等待」与「动作生效判定」，过滤光标闪烁并区分动画刷屏（still_changing），防止连续有效滚动被误杀。
  - title: 双保险急停与规则门控
    details: 独立协程 30ms 轮询 QueryKeymap（默认 Super+F12，穿透菜单/全屏 Grab）+ 主屏左上角 Fail-safe；黑名单热键与危险区非抢焦点终端确认。
---
