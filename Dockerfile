# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM golang:1.27.5-bookworm@sha256:d4287285014a0f2664e06158c254c19ac707abbdc2120e66cf6a5b6b6d29ed8f AS build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags='-s -w' -o /out/mcp-gateway ./cmd/mcp-gateway && \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags='-s -w' -o /out/registry ./cmd/registry && \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags='-s -w' -o /out/demo ./cmd/demo

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /out/mcp-gateway /mcp-gateway
COPY --from=build /out/registry /registry
COPY --from=build /out/demo /demo
USER 65532:65532
EXPOSE 8080 8081
ENTRYPOINT ["/mcp-gateway"]
