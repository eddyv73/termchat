# The build stage runs on the builder's own architecture and cross-compiles,
# so multi-platform images build without emulation.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
ARG TARGETOS TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/termchat-server ./cmd/termchat-server \
 && mkdir /out/data

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/termchat-server /termchat-server
COPY --from=build --chown=nonroot:nonroot /out/data /data
ENV TERMCHAT_ADDR=:8443 TERMCHAT_DATA=/data
VOLUME /data
EXPOSE 8443
# Exec form: the image has no shell.
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 CMD ["/termchat-server", "-healthcheck"]
ENTRYPOINT ["/termchat-server"]
