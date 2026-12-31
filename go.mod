module github.com/terraincognita07/pcloud-mcp

go 1.26.0

// Pin the build toolchain to a release with the latest stdlib security fixes.
// govulncheck reports nothing reachable from this code on 1.27.5; the previous
// pin, 1.26.4, had 22 advisories (net/http, crypto/tls, os, ...). Keep in sync
// with go-version in .github/workflows/ci.yml.
toolchain go1.27.5

require github.com/modelcontextprotocol/go-sdk v1.9.1

require (
	github.com/google/jsonschema-go v0.4.4 // indirect
	github.com/segmentio/asm v1.2.1 // indirect
	github.com/segmentio/encoding v0.5.4 // indirect
	github.com/yosida95/uritemplate/v3 v3.0.2 // indirect
	golang.org/x/oauth2 v0.38.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/time v0.16.0 // indirect
)
