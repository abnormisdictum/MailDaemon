# syntax=docker/dockerfile:1

# ---- build: static Go binary, cross-compiled on the native builder ----
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
ARG TARGETOS TARGETARCH VERSION=dev
ENV CGO_ENABLED=0 GOFLAGS=-trimpath
WORKDIR /src

COPY go.mod go.sum* ./
RUN go mod download && go mod verify

COPY cmd ./cmd
COPY internal ./internal
RUN GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -ldflags="-s -w -buildid= -X main.version=${VERSION}" -o /out/maildaemon ./cmd/maildaemon \
 && mkdir -p /out/data

# ---- runtime: no shell, no package manager, non-root ----
# distroless/static contains only CA certificates, tzdata and /etc/passwd.
FROM gcr.io/distroless/static-debian13:nonroot
COPY --from=build /out/maildaemon /maildaemon
COPY --from=build --chown=65532:65532 --chmod=700 /out/data /data
USER 65532:65532
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD ["/maildaemon", "healthcheck"]
ENTRYPOINT ["/maildaemon"]
CMD ["serve"]
