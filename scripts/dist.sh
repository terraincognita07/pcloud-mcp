#!/bin/sh
# Builds the release files into dist/: one archive per platform, SHA256SUMS over
# them, and VERSION and NOTES.md for the release workflow. Run it as `make dist`.
#
# The same commit and Go version give the same bytes, so anyone can rebuild a
# release and compare. Needs GNU tar and zip.
set -eu
umask 022
export TZ=UTC
date=@$(git log -1 --format=%ct)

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
	chmod 644 "dist/$name"/*.md "dist/$name/LICENSE"
	if [ "$os" = windows ]; then
		touch -d "$date" "dist/$name"/* "dist/$name"
		(cd dist && zip -qX "$name.zip" "$name" "$name/LICENSE" "$name/README.md" "$name/$bin")
	else
		tar -C dist --sort=name --owner=0 --group=0 --numeric-owner --mtime="$date" -cf - "$name" |
			gzip -n > "dist/$name.tar.gz"
	fi
	rm -r "dist/$name"
done

(cd dist && sha256sum pcloud-mcp_* > SHA256SUMS)
