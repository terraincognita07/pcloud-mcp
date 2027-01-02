#!/bin/sh
# Builds the release files into dist/: one archive per platform, SHA256SUMS over
# them, and VERSION and NOTES.md for the release workflow. Run it as `make dist`.
set -eu

version=$(go run ./cmd/pcloud-mcp version 2>&1 | awk '{print $2}')

rm -rf dist
mkdir dist
echo "$version" > dist/VERSION

# The changelog section of this version is the release text.
awk -v v="$version" '/^## \[/ { on = index($0, "## [" v "]") == 1; next } on' CHANGELOG.md > dist/NOTES.md
if ! grep -q '[^[:space:]]' dist/NOTES.md; then
	echo "CHANGELOG.md has no section [$version]" >&2
	exit 1
fi

for platform in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64; do
	os=${platform%/*} arch=${platform#*/}
	name="pcloud-mcp_${version}_${os}_${arch}"
	bin=pcloud-mcp
	[ "$os" = windows ] && bin=pcloud-mcp.exe
	mkdir "dist/$name"
	CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags="-s -w" -o "dist/$name/$bin" ./cmd/pcloud-mcp
	cp LICENSE README.md "dist/$name/"
	if [ "$os" = windows ]; then
		(cd dist && zip -qr "$name.zip" "$name")
	else
		tar -C dist -czf "dist/$name.tar.gz" "$name"
	fi
	rm -r "dist/$name"
done

(cd dist && sha256sum pcloud-mcp_* > SHA256SUMS)
