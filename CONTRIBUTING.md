# Contributing

## Get an app into the store

The store of Raitaro is the folder [`store/`](store/). An app is a folder in it with three small text
files, and it gets there with a pull request. No Go, no build.

**1. Make the folder.** Copy one that is close to yours, for example `store/memos`:

```
store/my-app/
  app.yml       name, version, description, ports, what it may use
  compose.yml   the containers
  icon.svg      square, under 200 KB
```

All keys and what an app can ask for are in [docs/apps.md](docs/apps.md#your-own-app-packages).

**2. Check it.** This finds nearly every mistake, on any computer with Go:

```bash
scripts/check-store.sh my-app
```

**3. Try it on a Raitaro**, best on signet:

```bash
tar c -C store my-app | ssh raitaro@NODE sudo raitaro app add -
```

It is now in the store of that node. Install it, use it, restart it, and look at its log
(`sudo raitaro app logs my-app`). Whoever has KVM and podman can build a test image instead:
`cd image && ./build.sh test && ./test.sh store-new my-app`.

**4. Open the pull request.** The same check runs there by itself. We then read the package, try it on a
test machine and in a cluster, sort it into a shelf of the store and translate its line. It comes to
everybody with the next version of Raitaro.

### What we take

- Free software with a public source, that people use and somebody maintains.
- Images from the project itself or a well-known builder, pinned as `name:1.2.3@sha256:...`, and at least
  two weeks old. Only one that closes a security hole may be younger.
- An app that asks for as little as it can. `internet` goes through a proxy; `network`, `files`, `media` and
  `lnd:invoice` need a reason in the pull request.
- No telemetry that cannot be switched off. Switch it off in `compose.yml`.
- A password from the start: `login` with `${RAITARO_SECRET}`, or say in the description that the first one
  to open the app becomes the administrator.
- A description of one or two plain sentences: what it is for, and what to know before installing.

What cannot work in Raitaro: apps that need the Docker socket, `privileged`, the network of the host, or
root on the node. There is no access that can spend from the Lightning wallet.

### A new version of an app

Raise `version` in `app.yml` together with the image and its digest. Every change needs a higher version, also
one of `compose.yml` only (`1.2.3-1`), because nodes compare it.

### Without us

You do not have to ask: a node takes a package over ssh, and a folder on any web server can be a
[store of your own](docs/apps.md#a-store-of-your-own) that others add.

## Anything else

Bugs and ideas: open an issue. For a change of the code, say in an issue first what you have in mind. Tests:
`cd node && go vet ./... && go test ./...`.

This repository gets one commit per version from us. An accepted pull request keeps its author.

Holes in security: please do not open an issue, write to us on Nostr (the address is on
[raijinhub.com](https://raijinhub.com/#community)).

What you send comes under the license of this repository, [AGPL-3.0-only](LICENSE).
