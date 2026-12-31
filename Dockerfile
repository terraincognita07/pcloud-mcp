# syntax=docker/dockerfile:1

# --- build stage ---
# Floating 1.27 tag: always present. The official image sets GOTOOLCHAIN=local,
# which ignores go.mod's toolchain pin; "auto" restores it, so an image older
# than the pin fetches the pinned release and stdlib fixes are assured.
FROM golang:1.27 AS build
ENV GOTOOLCHAIN=auto
WORKDIR /src

# Cache modules first.
COPY go.mod go.sum ./
RUN go mod download

# Build a static binary so the final image can be distroless/scratch-small.
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/pcloud-mcp ./cmd/pcloud-mcp

# --- runtime stage ---
# Distroless nonroot: no shell, no package manager, runs as uid 65532.
FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /home/nonroot

# Credentials live under the user config dir; point it at a writable, mountable path.
ENV XDG_CONFIG_HOME=/home/nonroot/.config

COPY --from=build /out/pcloud-mcp /usr/local/bin/pcloud-mcp

# Already nonroot via the base image; declare it explicitly for clarity.
USER nonroot:nonroot

# HTTP transport port (only meaningful for `serve --http`). Documentation only.
EXPOSE 8080

# Containers are the remote scenario, so default to authenticated HTTP. This
# requires PCLOUD_MCP_TOKEN in the environment and credentials mounted at
# $XDG_CONFIG_HOME/pcloud-mcp/credentials.json (created once via `pcloud-mcp auth`
# on a machine with a browser, then copied in). For the local stdio scenario,
# override the command with: `serve`.
ENTRYPOINT ["pcloud-mcp"]
CMD ["serve", "--http", ":8080"]
