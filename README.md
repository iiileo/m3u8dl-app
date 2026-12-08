# m3u8dl

M3U8 并发下载与合并工具（Wails v3 + React），支持导出 MP4。

## 开发

```bash
cd app
wails3 dev
```

## 打包

```bash
cd app
wails3 package
```

## CI

GitHub Actions 会在 `main` 分支推送 / PR / 手动触发时构建：

- Windows（`windows-latest`）
- macOS（`macos-latest`）

打 `v*` 标签时会自动发布 Release。
