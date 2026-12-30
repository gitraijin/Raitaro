# Raitaro 雷太郎

An operating system image that turns a computer or a virtual machine into your own Bitcoin and
Lightning node, with a desktop in the browser and apps to install. Three machines become a cluster:
when the one that runs Lightning fails, another takes over. Part of [RaijinHub](https://raijinhub.com).

**Beta.** The default network is signet (coins without value). Mainnet takes an explicit
confirmation on every machine, also on one that joins a cluster; keep the amounts small. Read
[docs/limits.md](docs/limits.md) before you put money on it.

## What it does

- **Few clicks.** The machine shows a QR code; the rest happens in the browser or on the phone.
- **One sealed image.** Debian 13, checked at every boot, updated as a whole, and back to the version
  before when the new one is not healthy.
- **Bitcoin Core with lnd or Core Lightning**, the Lightning database in Postgres, peers over Tor.
- **With a hardware wallet**: it can pay for channels, and they can pay out to it. A limit you set
  tells you when too much lies on the node.
- **Cluster.** An active machine, a standby with a live copy and a witness. Never two Lightning nodes at once: when
  it is unclear who may run it, nobody does.
- **Apps**: BTCPay Server, ThunderHub, Ride The Lightning, LNDg, Fulcrum, Mempool, Nextcloud, Immich, Jellyfin, Home
  Assistant, Vaultwarden, ArtCraft, Paperless and more, over 40 in all; in a cluster they move along, or stay on the machine you choose.
- **Sign in with the phone**: password, authenticator app, or a Nostr signer such as
  [Kinko](https://github.com/gitraijin/Kinko). [Kinko Gate](https://github.com/gitraijin/Kinko-Gate) for
  the terminal, and a gate in front of apps.
- Storage with RAID, backups, messages when something is wrong, graphics cards for apps.
- **Command line** for everything: `raitaro help`.

The guide is on [raijinhub.com/docs](https://raijinhub.com/docs/).

## Your app in the store

An app is a folder with three small text files, and it gets into the store with a pull request:
[CONTRIBUTING.md](CONTRIBUTING.md) says how.

## Get it

[raijinhub.com](https://raijinhub.com/#raitaro-get) always has the newest version:

- **ISO** for a PC or mini PC: write it to a USB stick, start from it, choose the disk.
- **qcow2** for KVM, Proxmox and the like (UEFI).
- **Docker** on a Linux host with KVM ([container/](container/)):

  ```bash
  curl -fsSL https://raijinhub.com/raitaro/release/raitaro-docker.tar.gz | tar -xz
  cd raitaro-docker
  echo "RAITARO_ADDRESS=$(hostname -I | cut -d' ' -f1)" > .env
  docker compose up -d
  ```

All three are the same system, and it updates itself: a new version appears on the desktop, one click
installs it, and it goes back by itself when the new one is not healthy.

## Layout

| Path | What |
|---|---|
| `node/` | `raitarod` (the service, with the web desktop) and `raitaro` (command line and console), in Go |
| `image/` | the system image: build, signing, tests in QEMU |
| `container/` | Raitaro for Docker |
| `apps/` | the apps that come with the image; `store/` the packages it offers |
| `docs/` | [architecture](docs/architecture.md), [apps](docs/apps.md), [limits](docs/limits.md) |
| `examples/` | an app package to start from |
| `webdev/` | the desktop in the browser without a node: `node webdev/preview.mjs` |

## Build and test

```bash
cd node && go vet ./... && go test ./...
cd image && ./build.sh test      # needs podman; signed with the test key in git
./test.sh                        # one node in QEMU, needs /dev/kvm; "cluster", "backup", ... for more
```

Versions are pinned in `install/versions.env`; Bitcoin Core and lnd are checked against the keys of their
signers. See [image/README.md](image/README.md).

## What it sends

Once a day a node asks raijinhub.com through Tor for a new version, and says which version it has and
whether it is a cluster. No name, no number, no address. The desktop shows it word for word, and it can be
turned off.

## License

[AGPL-3.0-only](LICENSE). Fonts, xterm.js and the logos of the apps belong to their projects and keep their own
terms (see the license files next to them).
