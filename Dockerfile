# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS builder
ARG TARGETOS=linux
ARG TARGETARCH=amd64
ARG VERSION=dev

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" \
    -o /out/wilma-hub ./cmd/wilma-hub

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=builder /out/wilma-hub /wilma-hub
EXPOSE 8080
USER 65532:65532
ENTRYPOINT ["/wilma-hub"]
