# raitaro-nwc, built from the source in this folder (install.sh step nwc).
ARG GO_IMAGE
FROM ${GO_IMAGE} AS build
WORKDIR /src
COPY src/go.mod src/go.sum ./
RUN go mod download
COPY src/ ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /raitaro-nwc .

# No shell, no packages: just the program.
FROM scratch
COPY --from=build /raitaro-nwc /raitaro-nwc
ENTRYPOINT ["/raitaro-nwc"]
