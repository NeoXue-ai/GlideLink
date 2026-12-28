#!/bin/zsh
# 一键编译打包全平台零依赖产物（在 macOS 上同时产出 Mac .app/.dmg 和 Windows 单文件 .exe）
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
DIST_DIR="$ROOT_DIR/dist"
APP_DIR="$DIST_DIR/GlideLink.app"
DMG_STAGE="$DIST_DIR/.dmg-stage"
ICONSET_DIR="$DIST_DIR/.AppIcon.iconset"

cd "$ROOT_DIR"
rm -rf "$DIST_DIR"
mkdir -p "$DIST_DIR"

echo "==> 1/5 运行全部单元测试与双端静态检查 (go vet)"
go test -race ./...
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go vet ./...

echo "==> 2/5 生成原生 macOS (.icns) 与 Windows (.syso) 多分辨率应用图标"
mkdir -p "$ICONSET_DIR"
MAC_SRC="$ROOT_DIR/packaging/assets/icon-macos.png"
WIN_SRC="$ROOT_DIR/packaging/assets/icon-windows.png"
if [[ ! -f "$MAC_SRC" || ! -f "$WIN_SRC" ]]; then
  swift "$ROOT_DIR/packaging/generate-icon.swift" "$DIST_DIR/.icon-1024.png"
  MAC_SRC="$DIST_DIR/.icon-1024.png"
  WIN_SRC="$DIST_DIR/.icon-1024.png"
fi
for sz in 16 24 32 48 64 256; do
  sips -z $sz $sz "$WIN_SRC" --out "$DIST_DIR/.win-${sz}.png" >/dev/null
done
for sz in 16 32 128 256 512; do
  sips -z $sz $sz "$MAC_SRC" --out "$ICONSET_DIR/icon_${sz}x${sz}.png" >/dev/null
  dbl=$((sz * 2))
  sips -z $dbl $dbl "$MAC_SRC" --out "$ICONSET_DIR/icon_${sz}x${sz}@2x.png" >/dev/null
done
iconutil -c icns "$ICONSET_DIR" -o "$DIST_DIR/.AppIcon.icns"
go run "$ROOT_DIR/packaging/gen-win-rsrc.go" "$ROOT_DIR/cmd/glidelink" \
  "$DIST_DIR/.win-16.png" "$DIST_DIR/.win-24.png" "$DIST_DIR/.win-32.png" \
  "$DIST_DIR/.win-48.png" "$DIST_DIR/.win-64.png" "$DIST_DIR/.win-256.png"
rm -rf "$ICONSET_DIR" "$DIST_DIR/.icon-1024.png" "$DIST_DIR"/.win-*.png

echo "==> 3/5 编译 macOS 原生应用 GlideLink.app ($(uname -m))"
mkdir -p "$APP_DIR/Contents/MacOS" "$APP_DIR/Contents/Resources"
cp "$ROOT_DIR/packaging/macos/Info.plist" "$APP_DIR/Contents/Info.plist"
mv "$DIST_DIR/.AppIcon.icns" "$APP_DIR/Contents/Resources/AppIcon.icns"
CGO_ENABLED=1 go build -trimpath -ldflags="-s -w" -o "$APP_DIR/Contents/MacOS/GlideLink" ./cmd/glidelink
codesign --force --deep --sign - "$APP_DIR" >/dev/null 2>&1 || true

echo "==> 4/5 打包 macOS 安装镜像 GlideLink-macOS-$(uname -m).dmg"
rm -rf "$DMG_STAGE"
mkdir -p "$DMG_STAGE"
cp -R "$APP_DIR" "$DMG_STAGE/"
ln -s /Applications "$DMG_STAGE/Applications"
hdiutil create -volname "GlideLink" -srcfolder "$DMG_STAGE" -ov -format UDZO "$DIST_DIR/GlideLink-macOS-$(uname -m).dmg" >/dev/null
rm -rf "$DMG_STAGE"

echo "==> 5/5 交叉编译 Windows 零依赖单文件 GlideLink-Windows-x64.exe & arm64.exe"
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -H windowsgui" -o "$DIST_DIR/GlideLink-Windows-x64.exe" ./cmd/glidelink
GOOS=windows GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -H windowsgui" -o "$DIST_DIR/GlideLink-Windows-arm64.exe" ./cmd/glidelink

(cd "$DIST_DIR" && shasum -a 256 GlideLink-macOS-*.dmg GlideLink-Windows-*.exe > SHA256SUMS.txt)

echo ""
echo "✅ 全平台构建完成！产物位于 ${DIST_DIR}："
ls -lh "$DIST_DIR"
