# Agenterm 项目介绍动画

一支 15 秒的中文短片，从「软件打不开」讲到排查结果。你告诉 AI 要查什么，对方在电脑上确认授权，AI 再远程检查启动日志。对话、授权和排查结果均以动画示意。

[观看已导出的 1080p MP4](../agenterm-intro-zh.mp4)

## 预览与导出

在本目录执行：

```sh
npm ci
npm run studio  # 在 Remotion Studio 预览
npm run check   # 类型检查
npm run render  # 导出 out/agenterm-intro-zh.mp4
```

字幕和画面在 `src/intro.tsx`，配色和排版在 `src/style.css`，镜头和音效的时间点在 `src/timing.json`。预览和导出时会自动生成节拍与提示音。静音也能看懂完整流程。
