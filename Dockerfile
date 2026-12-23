FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/termchat-server ./cmd/termchat-server \
 && mkdir /out/data

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/termchat-server /termchat-server
COPY --from=build --chown=nonroot:nonroot /out/data /data
ENV TERMCHAT_ADDR=:8443 TERMCHAT_DATA=/data
VOLUME /data
EXPOSE 8443
ENTRYPOINT ["/termchat-server"]
