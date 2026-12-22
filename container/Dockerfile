# Raitaro for Docker: the unchanged Raitaro system in a small virtual machine.
# This image holds only what starts the machine. The system itself is loaded at
# the first start, its signature is checked, and from then on it keeps itself up
# to date from its own desktop, like Raitaro on any other machine. So there is no
# new container image for a new version.
FROM debian:trixie-slim
RUN apt-get update -q \
 && apt-get install -y -q --no-install-recommends qemu-system-x86 qemu-utils ovmf \
      curl ca-certificates openssl jq nftables iproute2 dnsmasq-base socat tini \
 && rm -rf /var/lib/apt/lists/*
COPY start.sh /usr/local/bin/raitaro-start
COPY release.crt /usr/share/raitaro/release.crt
VOLUME /raitaro
STOPSIGNAL SIGTERM
HEALTHCHECK --start-period=10m --interval=1m --timeout=10s CMD curl -fsSk -o /dev/null https://172.31.255.2/ || exit 1
ENTRYPOINT ["tini", "--", "bash", "/usr/local/bin/raitaro-start"]
