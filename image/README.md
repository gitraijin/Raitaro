# Raitaro image

The operating system image for a VM today, and for bare metal later. The plan
behind it is in [docs/architecture.md](../docs/architecture.md). **Beta:
signet by default**; mainnet needs an explicit confirmation (`--accept-test-build`)
and stays for small amounts.

```bash
./build.sh          # out/raitaro_<version>.qcow2; needs podman
./build.sh test     # the test image: out/raitaro_<version>-test.qcow2, full sudo for the tests
./test.sh           # builds the test image, boots it in QEMU, tests one node; needs podman and /dev/kvm
./test.sh cluster   # three machines, a Lightning peer, payments, failures (~30 min)
./test.sh update    # A/B update chain over every -test set in out/: bounded ESP,
                    # slot by UUID, one ESP-full abort with rollback (~30-45 min)
cd ../node && go test ./...
```

| Path | What |
|---|---|
| `mkosi.conf`, `mkosi.repart/` | packages and the partitions of the shipped image |
| `mkosi.extra/` | files in the image; `usr/lib/repart.d` makes slot B, /var and /data at first boot |
| `mkosi.profiles/`, `mkosi.test/` | the test build (profile `test`): full sudo for the image tests |
| `mkosi.postinst.chroot` | users with fixed numbers, removes keys made while building |
| `fetch.sh` | Bitcoin Core and lnd, signatures checked, versions from `install/versions.env` |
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

## Not there yet

- Debian packages are not pinned to a snapshot, so two builds can differ.
- A cluster on mainnet: refused until it has been tested there ([limits](../docs/limits.md)).
- Automatic recovery from a boot image the firmware cannot load.
