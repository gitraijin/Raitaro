# BlindBit Oracle from source at a pinned commit (see versions.env).
ARG GO_IMAGE
ARG RUN_IMAGE
FROM ${GO_IMAGE} AS build
ARG BLINDBIT_COMMIT
WORKDIR /src
COPY src/ .
RUN test "$(cat .commit)" = "$BLINDBIT_COMMIT" \
 && go mod download \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /blindbit-oracle ./cmd/blindbit-oracle

FROM ${RUN_IMAGE}
COPY --from=build /blindbit-oracle /blindbit-oracle
ENTRYPOINT []
