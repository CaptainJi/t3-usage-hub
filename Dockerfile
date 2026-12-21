# syntax=docker/dockerfile:1

FROM golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .

ARG VERSION=dev
ARG COMMIT=unknown
ARG BUILD_DATE=unknown
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath \
      -ldflags="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.buildDate=${BUILD_DATE}" \
      -o /out/t3-usage-hub ./cmd/t3-usage-hub

# The final image contains only the static binary and CA certificates:
# no shell, no package manager, no libc.
FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/t3-usage-hub /t3-usage-hub
USER 65532:65532
EXPOSE 8318
ENTRYPOINT ["/t3-usage-hub"]
CMD ["serve", "--config", "/etc/t3-usage-hub/config.yaml"]
