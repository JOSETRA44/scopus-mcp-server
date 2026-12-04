# syntax=docker/dockerfile:1
# Multi-stage build: a static binary on distroless, running as non-root.

FROM --platform=$BUILDPLATFORM golang:1.26.11 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
ARG TARGETOS TARGETARCH
ARG VERSION=dev
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/scopus-mcp ./cmd/scopus-mcp

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/scopus-mcp /scopus-mcp
USER nonroot:nonroot
ENV SCOPUS_MCP_ADDR=:8080 LOG_FORMAT=json
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 CMD ["/scopus-mcp", "healthcheck"]
ENTRYPOINT ["/scopus-mcp"]
CMD ["serve"]
