# 云桥lite

云桥lite 是一款局域网文件分享与接收工具。发布端支持 Windows，macOS 试用版面向搭载 Apple 芯片并运行 macOS 15 或更新版本的 Mac。发布者通过浏览器工作台分享本机文件和目录，或创建独立的收件链接。同网访客可用浏览器预览、下载或上传文件。上传支持断点续传，核心功能可在局域网内离线使用。

## 本地调试

在 Windows 上准备 Go 1.27.4 和 Node.js 22.12 或更高版本，从项目根目录执行以下命令。构建脚本会安装前端依赖、检查 TypeScript、构建前端并运行 Go 测试。

```powershell
./scripts/build.ps1 -OutputName shareport-lite-debug.exe
$debugData = Join-Path $env:TEMP 'SharePortLite-dev'
./out/shareport-lite-debug.exe serve --data-dir $debugData --lan-port 4177
```

程序会打开默认浏览器，并在 Windows 通知区域显示云桥lite 图标。左键打开工作台，右键可以打开工作台或退出。图标也可能出现在任务栏的隐藏图标区。关闭浏览器后，分享和接收会继续运行。调试数据和 `logs\service.log` 位于 `$debugData`，调试时也可以按 `Ctrl+C` 退出。

浏览器回归在项目根目录运行 `npm --prefix web run test:e2e`，需要 Edge、Chrome 和可用的局域网 IPv4 地址。

## 构建独立的 Windows 发行版 EXE

发行版版本号统一写在 [VERSION](VERSION) 中。发布时将文件内容更新为 `X.Y.Z`，Windows 和 macOS 的发行构建都会读取这个值。

从项目根目录执行以下命令。`-WindowsGUI` 构建发行版，程序启动时不显示控制台窗口。

```powershell
./scripts/build.ps1 -WindowsGUI
```

产物为 `out/shareport-lite.exe`，可直接双击运行。此流程无需 Inno Setup。

## 打包 Windows 安装包

在 Windows 构建机安装 Inno Setup 6.7.4，从项目根目录运行打包命令。若脚本未找到 `ISCC.exe`，用 `-InnoCompiler` 指定其完整路径。 [Inno Setup 下载](https://jrsoftware.org/inno-setup/downloads)

```powershell
./scripts/package.ps1
```

产物位于 `out`，包括 `shareport-lite-X.Y.Z-win-x64-setup.exe` 和对应的 `.sha256` 文件。

## 构建和发布 macOS 试用版

在 Apple Silicon Mac 安装 Xcode 命令行工具、Go 1.27.4 和 Node.js 22.12 或更高版本。在项目根目录执行以下命令。调试包使用独立的 `~/Library/Application Support/SharePortLite-dev` 和钥匙串条目。

```bash
bash scripts/build-macos.sh
open 'out/macos-dev/云桥lite.app'
```

调试包重建时可运行 `bash scripts/build-macos.sh development out/macos-next`，将新包写入独立目录。

在本机验证发行版可运行 `bash scripts/build-macos.sh release`，产物位于 `out/macos-release/云桥lite.app`。

从访达打开应用会启动默认浏览器，并在 macOS 菜单栏显示云桥lite 图标。点击图标可打开工作台或退出。Windows 和 macOS 登录后启动时会显示图标，浏览器保持关闭，直到你打开工作台。

在 Mac 上运行浏览器回归前，从 `web` 执行 `npx playwright install chromium webkit`。返回项目根目录后执行 `npm --prefix web run test:e2e`。自动化覆盖浏览器流程，Finder、原生选择器、钥匙串和登录项使用签名包在桌面会话中验收。

正式试用包需要构建机已有 Developer ID Application 签名证书和已保存的 `notarytool` 钥匙串配置。将 `SHAREPORT_MAC_SIGN_IDENTITY` 设为完整证书名称，将 `SHAREPORT_MAC_NOTARY_PROFILE` 设为配置名，在项目根目录运行以下命令。

```bash
bash scripts/package-macos.sh
```

脚本将 `.app`、DMG 和 SHA-256 校验文件写入 `out/macos-X.Y.Z`。挂载 DMG 后，将应用拖到「应用程序」并从访达打开。没有共享「应用程序」目录写权限时，可拖到自己主目录下的 `Applications`。正式版数据目录为 `~/Library/Application Support/SharePortLite`。

升级前从菜单栏退出云桥lite，再替换 `.app`。新版首次打开时会备份现有数据库，备份文件为 `shareport-before-upgrade.sqlite3`。卸载前可在 macOS 的登录项设置中移除云桥lite，再退出应用并将 `.app` 移到废纸篓。应用数据和已接收文件会保留。

收件和发布目录首发覆盖本地 APFS 卷。访问桌面、文稿、下载和外接卷时，按 macOS 提示授权所需位置。如果同网设备连接超时，在「系统设置 → 网络 → 防火墙」中检查云桥lite 的入站权限。

## GitHub Actions 自动打包

推送与 [VERSION](VERSION) 一致的 `vX.Y.Z` 标签会触发 Windows x64 和 macOS Apple Silicon 打包。也可以在 **Actions → Build installers → Run workflow** 手动构建选定的分支，版本号取自该分支的 `VERSION`。运行完成后，在 **Artifacts** 下载 Windows `.exe` 或 macOS `.dmg` 及对应的 SHA-256 校验文件。

Windows 任务可独立运行。macOS 签名和公证需要在 **Settings → Secrets and variables → Actions** 配置以下仓库密钥。

| Secret | 值 |
| --- | --- |
| `MACOS_CERTIFICATE_P12_BASE64` | 包含 Developer ID Application 证书和私钥的 `.p12` 文件，使用 Base64 编码。 |
| `MACOS_CERTIFICATE_PASSWORD` | 导出 `.p12` 时设置的密码。 |
| `APPLE_NOTARY_API_KEY_P8_BASE64` | 用于公证的 App Store Connect 团队 API 密钥 `.p8` 文件，使用 Base64 编码。 |
| `APPLE_NOTARY_KEY_ID` | App Store Connect API 密钥的 Key ID。 |
| `APPLE_NOTARY_ISSUER_ID` | App Store Connect API 团队密钥的 Issuer ID。 |
