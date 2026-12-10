# Builds all server binaries (ingestion, processor, sip-kpi, monitoring-report, homer-pruner).
# Build context: repository root.
FROM golang:1.26-alpine AS build
WORKDIR /src
ARG GOPROXY=https://proxy.golang.org,direct
ENV CGO_ENABLED=0 GOFLAGS=-trimpath GOPROXY=${GOPROXY}
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN mkdir -p /out && for b in ingestion processor sip-kpi homer-pruner $(ls cmd | grep -x monitoring-report); do \
      go build -ldflags "-s -w -X github.com/pumper/monitoring/internal/agent.Version=${VERSION}" -o /out/$b ./cmd/$b || exit 1; done

FROM alpine:3.22
RUN apk add --no-cache ca-certificates tzdata && adduser -D -H -u 10001 monitor
COPY --from=build /out/ /usr/local/bin/
COPY config/kpi.yaml /etc/monitoring/kpi.yaml
USER 10001
ENTRYPOINT []
