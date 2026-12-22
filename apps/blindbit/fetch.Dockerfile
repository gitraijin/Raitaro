# BlindBit Oracle for "raitaro app install blindbit": the same build as
# Dockerfile, but it fetches the source itself at the pinned commit, since the
# image has no git. install.sh (the old line) still uses Dockerfile.
ARG GO_IMAGE
ARG RUN_IMAGE
FROM ${GO_IMAGE} AS build
ARG BLINDBIT_COMMIT
RUN apk add --no-cache git \
 && git clone -q https://github.com/setavenger/blindbit-oracle /src \
 && git -C /src -c advice.detachedHead=false checkout -q "$BLINDBIT_COMMIT" \
 && test "$(git -C /src rev-parse HEAD)" = "$BLINDBIT_COMMIT"
WORKDIR /src
RUN go mod download \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /blindbit-oracle ./cmd/blindbit-oracle

FROM ${RUN_IMAGE}
COPY --from=build /blindbit-oracle /blindbit-oracle
ENTRYPOINT []
