import { defineConfig } from 'vitepress'

export default defineConfig({
  lang: 'zh-CN',
  title: 'computer-use',
  description: '让 AI 帮你操作 Linux X11 桌面：轻量级桌面自动化工具与 MCP Server',

  base: process.env.VITEPRESS_BASE || '/',
  lastUpdated: true,

  themeConfig: {
    nav: [
      { text: '首页', link: '/' },
      { text: '快速开始', link: '/user/getting-started' },
      { text: '使用示例', link: '/user/usage' },
      { text: '接入 AI', link: '/user/mcp' },
      { text: '安全', link: '/user/safety' },
      {
        text: '参考',
        items: [
          { text: '配置与参数', link: '/user/configuration' },
          { text: '名词解释', link: '/user/glossary' },
          { text: 'MCP 参数与工具参考', link: '/dev/reference' },
          { text: '架构与原理', link: '/dev/architecture' },
          { text: '语义定位与图标检测', link: '/dev/semantic-locate' },
          { text: '性能分析与优化', link: '/dev/performance' }
        ]
      }
    ],

    sidebar: {
      '/user/': [
        {
          text: '指南',
          items: [
            { text: '快速开始', link: '/user/getting-started' },
            { text: '使用示例', link: '/user/usage' },
            { text: '接入 AI 客户端（MCP）', link: '/user/mcp' },
            { text: '配置与参数', link: '/user/configuration' },
            { text: '安全与急停', link: '/user/safety' },
            { text: '名词解释', link: '/user/glossary' }
          ]
        }
      ],
      '/dev/': [
        {
          text: '技术参考',
          items: [
            { text: '文档总览', link: '/dev/' },
            { text: 'MCP 参数与工具参考', link: '/dev/reference' },
            { text: '架构与原理', link: '/dev/architecture' },
            { text: '语义定位与图标检测', link: '/dev/semantic-locate' },
            { text: '性能分析与优化', link: '/dev/performance' }
          ]
        }
      ]
    },

    socialLinks: [
      { icon: 'github', link: 'https://github.com/devcxl/computer-use' }
    ],

    search: {
      provider: 'local'
    },

    outline: {
      label: '本页目录',
      level: [2, 3]
    },

    docFooter: {
      prev: '上一页',
      next: '下一页'
    },

    lastUpdated: {
      text: '最后更新于'
    },

    footer: {
      message: '基于 Go + 纯 Go X11 (xgb) 构建',
      copyright: 'Copyright © 2026 devcxl'
    }
  }
})
