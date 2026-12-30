# Raitaro image

The operating system image for a VM today, and for bare metal later. The plan
behind it is in [docs/architecture.md](../docs/architecture.md). **Beta:
signet by default**; mainnet needs an explicit confirmation (`--accept-test-build`)
and stays for small amounts.

```bash
./build.sh          # out/raitaro_<version>.qcow2; needs podman
RAITARO_SIGN_KEY=.. RAITARO_SIGN_CERT=.. ./build-installer.sh   # out/raitaro_<version>.iso
./build.sh test     # the test image: out/raitaro_<version>-test.qcow2, full sudo for the tests
./test.sh           # builds the test image, boots it in QEMU, tests one node; needs podman and /dev/kvm
./test.sh cluster   # three machines, a Lightning peer, payments, failures (~30 min)
./test.sh update    # A/B update chain over every -test set in out/: bounded ESP,
                    # slot by UUID, one ESP-full abort with rollback (~30-45 min)
./test.sh installer # the ISO as a disc and as a stick: install, then start the machine
./test.sh upgrade FROM TO   # a node in use, with a channel and all apps, to another version and back
./test.sh store-apps FROM TO # Files, Pi-hole, Hermes and Ollama over an update, then their own
./test.sh docker FROM TO    # the container: first start, update inside, stop, new container
cd ../node && go test ./...
```

| Path | What |
|---|---|
| `mkosi.conf`, `mkosi.repart/` | packages and the partitions of the shipped image |
| `mkosi.extra/` | files in the image; `usr/lib/repart.d` makes slot B, /var and /data at first boot |
| `mkosi.profiles/`, `mkosi.test/` | the test build (profile `test`): full sudo for the image tests |
| `mkosi.postinst.chroot` | users with fixed numbers, removes keys made while building |
| `fetch.sh` | Bitcoin Core and lnd, signatures checked, versions from `install/versions.env` |
| `netmap.sh`, `netmap/` | the map of the Lightning network for Core Lightning on prune nodes, made before a release on a full node |
| `installer/` | the system on the ISO that writes Raitaro to a disk |
| `../container/` | Raitaro for Docker |
| `builder/` | the build container, with the boot splash |
| `test/` | boot test, cluster test (`lan.py` is a switch with cables to pull), A/B update chain (`abupdate.py`) |
| `../node/` | `raitarod` (service), `raitaro` (command line and console) |

## Run it

UEFI, virtio disk, 4 GB of memory or more. Grow the disk
before the first start, /data takes what is left:

```bash
qemu-img resize raitaro_0.4.0.qcow2 120G
virt-install --name raitaro-test --memory 4096 --vcpus 4 --osinfo debian13 \
  --boot uefi,firmware.feature0.name=secure-boot,firmware.feature0.enabled=no \
  --disk raitaro_0.4.0.qcow2,bus=virtio --network bridge=<bridge>,model=virtio \
  --graphics vnc --import
```

The screen then shows the QR code. For ssh, hand over a key with
`raitaro ssh-key add` or as systemd credential `raitaro.ssh_key` (see
`test/vm.py`). User `raitaro`, keys only.

For a real machine, write the ISO to a USB stick (`dd if=raitaro_0.4.0.iso of=/dev/sdX bs=4M
conv=fsync`), start from it and choose the disk. For Docker see `../container/compose.yaml`.

## Not there yet

- Debian packages are not pinned to a snapshot, so two builds can differ.
- A cluster on mainnet: refused until it has been tested there ([limits](../docs/limits.md)).
- Automatic recovery from a boot image the firmware cannot load.
