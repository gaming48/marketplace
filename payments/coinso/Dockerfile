# syntax=docker/dockerfile:1.7
FROM --platform=$BUILDPLATFORM golang:1.27 AS build
WORKDIR /src
COPY go.mod ./
COPY internal/ internal/
COPY payments/coinso/ payments/coinso/
ARG TARGETOS TARGETARCH
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w" -o /out/adapter ./payments/coinso

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/adapter /adapter
USER 65532:65532
ENTRYPOINT ["/adapter"]
