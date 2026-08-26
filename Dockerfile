FROM golang:1-alpine3.22 AS builder
RUN apk add --no-cache git ca-certificates build-base
COPY . /build
WORKDIR /build
RUN ./build.sh

FROM alpine:3.22
ENV UID=1337 \
    GID=1337
RUN apk add --no-cache su-exec ca-certificates bash jq yq-go curl
COPY --from=builder /build/matrix-xbox-bridge /usr/bin/matrix-xbox-bridge
COPY --from=builder /build/docker-run.sh /docker-run.sh
VOLUME /data
CMD ["/docker-run.sh"]
