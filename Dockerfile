# syntax=docker/dockerfile:1

FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY cmd ./cmd
COPY internal ./internal
ARG VERSION=dev
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux go build -trimpath \
    -ldflags="-s -w -X main.version=${VERSION}" \
    -o /out/eve-sde-server ./cmd/eve-sde-server

FROM gcr.io/distroless/static-debian13:nonroot
# The pack comes first, in its own layer. It changes only with a new SDE
# release, so a code-only release rebuilds and pushes just the binary.
COPY data/sde.pack /data/sde.pack
COPY --from=build /out/eve-sde-server /eve-sde-server
EXPOSE 8080 9090
ENTRYPOINT ["/eve-sde-server"]
