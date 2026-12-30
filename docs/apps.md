# Apps (extensions)

Goal: others can publish apps for Raitaro, like Umbrel's app store, without
turning the node into a web dashboard.

## Today

An app is a folder in `/opt/raitaro/apps/<id>/`:

- `app.yml`: id, name, version, description, `needs` (bitcoind, and the
  Lightning program: `lnd`, `cln` for Core Lightning, or `lightning` for whichever
  the node runs), data dir, ports
  and who may reach them (`lan`, `tailnet`).
- `compose.yml`: containers on the host network, binding to 127.0.0.1 unless a port
  is listed in `app.yml`.
- `setup.sh`: what `raitaro app install <id>` runs once as root.
- `follows: lnd` (or `cln`) in `app.yml` (optional): raitarod restarts the app each time
  that becomes active (after a boot, an update, an lnd restart) -- for apps
  that connect to lnd only once, at their start.
- `open:` in `app.yml` (optional): the app's web page, for the Open button on
  the desktop. `{host}` is the name the browser reaches the node by, `${VAR}`
  comes from the app's `.env`: `http://{host}:23000`.
- `asks:` in `app.yml` (optional): secrets the user has to give, by the name of
  their file in the secrets; `name?` is optional. The desktop asks for them
  before the install (`tailscale-auth-key`, `loki-url?`).
- `full` among `needs`: the app needs every block, a prune node refuses it.
- `dump:` in `app.yml` (optional): the command whose output is the app's backup,
  run in one of its containers by `raitaro app dump <id>` (stdout).
- `metrics: <service> <script>` in `app.yml` (optional): a file next to it that
  raitarod runs with `sh` in that container every 30 s; it prints Prometheus
  samples, and only those named `raitaro_<app>_...` are kept (BTCPay: invoices,
  payjoin payments). They reach Prometheus through the monitoring app.
- `sni: <port> <host> ...` in `app.yml` (optional): host names raitarod
  passes on port 443, still encrypted, to the app's own TLS front on that port
  (one of its `ports:`), only from the zones that port is open to. `${VAR}`
  and `${VAR:-default}` come from the app's `.env`. ThunderHub's Caddy on 8443
  gets `thunderhub.raijinhub.com` and `btcpay.raijinhub.com` this way. A name
  two apps claim goes to neither; everything else on 443 is the web app.

**Ports and the firewall.** Each port in `app.yml` names who may reach it:
`tailnet` (what arrives on the tailnet interface, `tailscale0`), `lan` (private
source addresses on any other interface, not the cluster link) and `tor`
(nothing to open: Tor comes over loopback). Once an app is installed (its
`.env` exists), raitarod writes these rules into the `access` chain of the
firewall, and again within a minute when something emptied it. A port without
`access` stays closed; ports of the node itself (22, 443, 8080, 9735, the
cluster's) are refused. lnd's REST port joins the same chain with
`raitaro use lnd-rest tailnet` (and leaves it with `off`). The zones are not
tied to Tailscale: a Headscale tailnet uses the same interface, another VPN
adds its interface to the tailnet zone (`tailnetIfaces` in
`node/internal/node/firewall.go`).

`raitaro app list` shows them. `raitaro app install <id>` runs the app's setup:
the user, the data dir, the config with the secrets and the `.env` for docker
compose. The image root is read-only, so all of that lands under the app's
data dir (`/data/apps/<id>`). `raitaro app start|stop|restart|status|logs|update <id>`
drives the containers.

## On the web desktop

The desktop installs, starts, stops, restarts and removes the apps of the image
(`node/internal/node/apps.go`). A browser names an app and hands over what its
`asks:` lists, nothing else. `setup.sh` runs in a unit of its own, outside
raitarod's sandbox; then raitarod pulls the images through Docker's API, which
gives the progress in bytes, and starts the containers. A failed install is taken
back: the next try starts over. **Remove keeps the data** under `/data/apps/<id>`
and deletes only the `.env`, so the ports close and a new install carries on.

## Your own app (packages)

Anybody can make an app for Raitaro; the node's operator puts it into the store of
the node. A package is a folder with two or three files, `app.yml`, `compose.yml`
and `icon.svg` (optional), at most 1 MB. `examples/blockclock` is a small one that
works.

    raitaro app check blockclock          # on any machine with the raitaro program
    tar c blockclock | ssh raitaro@node sudo raitaro app add -

Then it stands in the store of the desktop, with what it may do, and installs like
any other app. Adding a newer version updates an installed app. `raitaro app drop
<id>` takes it out again. A browser session cannot add apps, only ssh or the console.

`app.yml` (every key that is not listed is an error):

| Key | |
| --- | --- |
| `id`, `name`, `version`, `description` | required |
| `author` | who made it |
| `needs` | what it may use, see below |
| `ports` | `- { port: 4033, name: web, access: [lan, tailnet], to: "web:8000" }`: the port on the node (from 1024 up) and the service behind it |
| `open` | its page, `http://{host}:4033/` |
| `cluster` | `one` (default), `each` or `follow`, see "In a cluster" |
| `login` | the user to sign in with, when the password is `${RAITARO_SECRET}`; the desktop then shows both |
| `skip` | folders of the app that a backup leaves out, because they can be made again: `[cache]` |
| `gate_free` | paths that programs without a browser need, which stay open behind a gate (below): `[/api/]` |

A port with `https: true` is served over HTTPS: raitarod ends the TLS and hands the
request to the container over plain HTTP, with `X-Forwarded-Proto` and the like.
`${RAITARO_URL}` is the address the app is reached at. The certificate is one of the
node's own until a real one is given (`raitaro app name ID NAME`, then `raitaro app
cert ID FOLDER` with `fullchain.pem` and `privkey.pem`, or on the app's page).

A port with `dns: true` takes UDP as well, and what arrives at port 53 of the node is
led to it; `smb: true` does the same with port 445, for a file server. Only one app can
have each.

`needs`, and what the app finds in `compose.yml` for it:

| Need | Variable | |
| --- | --- | --- |
| `bitcoind` | `${RAITARO_BITCOIN_URL}` | JSON-RPC without a password: reading the chain and the mempool, sending transactions, block templates (`bitcoinCalls` in `packages.go`) |
| `full` | | the app needs every block |
| `lnd:readonly` | `${RAITARO_LND_URL}` | lnd's REST; raitarod adds the macaroon, the app never has it |
| `lnd:invoice` | `${RAITARO_LND_URL}` | the same, for making invoices and seeing them paid |
| `electrum` | `${RAITARO_ELECTRUM}` | `host:port` of Fulcrum, if it runs on the same machine |
| `tor` | `${RAITARO_TOR}` | SOCKS5 `host:port`, the way to the internet through Tor |
| `internet` | `HTTP_PROXY` and its relatives, set by raitarod | HTTP(S) to public addresses. The home network, the tailnet and the node itself stay closed, unless the user allows single addresses (`raitaro app allow`, or on the app's page) |
| `dns` | `${RAITARO_DNS}` | names in the internet; raitarod asks Quad9 or Cloudflare over TLS |
| `network` | | the home network and the internet without a proxy, and mDNS to find devices. The node, the tailnet, the cluster and other apps stay closed |
| `media` | the other app's id as a host name | a closed network the media apps share, so that Radarr finds Transmission and Seerr finds Jellyfin. The app names in `knows: [transmission, jellyfin]` whom it calls, at the port the program listens on. Only the service behind its first port is in there; it leads neither to the node nor to other apps, but every app with `media` can be called by the others. They live in one place, like those with `files` |
| `gpu` | | a graphics card, if the user hands one over (`raitaro app devices ID any`). For AMD a service may name another image, `image_amd` |
| `serial` | | USB sticks for Zigbee and the like, if the user hands them over (`raitaro app devices ID serial`) |
| `files` | | the shared folder of the machine, as the volume `files:/path` or `files:/path:ro`, owned by user 1000. The apps that use it live in one place, see "In a cluster" |

`${RAITARO_NETWORK}` and `${RAITARO_SECRET}` (random, made once) are always there.
A plain `$` is written `$$`. There is no access that can spend money, and no gRPC.

`compose.yml` knows `image`, `command`, `entrypoint`, `environment`, `volumes`,
`tmpfs`, `user`, `working_dir`, `depends_on`, `healthcheck`, `mem_limit` (1g unless
set), `shm_size`, `read_only` and `stop_grace_period`; images are pinned
(`name:1.2@sha256:...`), volumes are folders of the app (`./data:/var/lib/app`).
Services reach each other by name.

**What keeps an app in its box.** Nothing of a package runs as root on the node, and
its compose file never reaches Docker: `node/internal/pack` reads it strictly and
raitarod writes a new one. All capabilities but the few an ordinary image needs are
dropped, `no-new-privileges` is set. Each app has a bridge network of its own;
forwarding is closed, so there is no internet but through the proxy and no LAN, and the firewall chain
`appnet` lets it reach only what it was granted on the gateway, not ssh, the web app
or other apps. What remains is the kernel all containers share: an app from
somebody you do not trust at all does not belong on a node with money.

## The apps that come with Raitaro as packages

`store/` holds packages like the one above; the image has them under
`/opt/raitaro/store`. They are only offered until somebody installs one, and they run
in the same box as anybody else's. An installed one keeps its version until the user
takes the newer one of the image (`raitaro app update <id>`, as with the apps that are part
of the image), so **every change to a
package needs a higher version**, also one of its compose file only (`3.3.2-1`).
Images are pinned by digest, to releases that are at least two weeks old; only one that
closes security holes may be younger.

| App | | Good to know |
| --- | --- | --- |
| `mempool` | explorer | On a prune node: blocks and fees, but no confirmed transactions (bitcoind has no index there); the start script makes the backend read whole blocks instead |
| `public-pool` | solo mining, port 4033 | No TLS and no Stratum V2 |
| `files` | FileBrowser Quantum | the shared folder |
| `shares` | the shared folder as a network drive (Samba) | `\\ADDRESS\Shared`, `smb://ADDRESS/Shared`; Time Machine works |
| `immich`, `jellyfin` | photos, films | The first one to open it becomes the administrator |
| `nextcloud` | files, calendar, contacts | |
| `uptime-kuma` | watches services and tells when one is down | The simple choice next to `monitoring`, which only hands out figures for a Prometheus of your own. It sees the home network and the internet, not the node, the tailnet or other apps |
| `pihole` | DNS for the home network | |
| `opencode`, `hermes`, `openclaw` | agents | They see nothing of the node. OpenClaw's page asks for the token only: a small door in its package passes the browser on from inside, so that OpenClaw does not want it approved on a console |
| `artcraft` | editors for photos, drawings, video and 3D | A Linux desktop in the browser (HTTPS); the shared files are in `/projects`. One desktop for everybody who has the password |
| `audiobookshelf`, `navidrome`, `romm` | audiobooks, music, old games | They read the shared files; RomM wants `roms/PLATFORM` there |
| `transmission`, `metube` | torrents, videos from the web | Into `Downloads` and `Videos` of the shared files. Transmission has `network`: torrents do not go through a proxy |
| `radarr`, `sonarr`, `prowlarr`, `seerr` | films, series, where to search, wishes | They reach each other, Transmission and Jellyfin by their ids (`media`): `transmission` port 9091 with its user and password, `http://radarr:7878`, `http://sonarr:8989`, `http://prowlarr:9696`, `jellyfin` port 8096. Films and downloads are both under `/files`, so a finished one is linked, not copied |
| `komga` | comics and e-books | It reads the shared files |
| `buchlover` | a book collection | It has no sign-in of its own; the package asks for `admin` and the password before every request. Books come by ISBN, or from a Buchliebhaber folder or backup in the shared files (`/ebooks`) |
| `paperless`, `stirling-pdf` | documents, PDFs | Paperless takes in what lands in `Scans` of the shared files |
| `syncthing` | the same folders on all devices | `network`; only TCP 22000 reaches it from outside, it finds the rest by itself |
| `actual`, `mealie`, `memos`, `trilium`, `karakeep`, `freshrss` | budget, recipes, notes, bookmarks, news | Actual and Karakeep over HTTPS |
| `n8n`, `forgejo`, `searxng`, `ntfy`, `changedetection`, `it-tools` | workflows, git, search, messages, watching pages, small tools | SearXNG gets the proxy written into its settings, it does not look for one. git over ssh is on port 2223 |
| `linkwarden`, `vikunja`, `bookstack`, `homebox` | bookmarks, tasks, a wiki, belongings | BookStack starts with a known password that has to be changed, its page says so. Anybody who opens Vikunja can make an account |
| `firefly-iii`, `wallos`, `ghostfolio`, `kimai` | money, subscriptions, shares, working hours | |
| `openwerkstatt` | invoices and a cash register for car workshops | It has no sign-in of its own at first; the package switches it on for every company, with `admin`. `network` for card terminals and mail servers |
| `grafana`, `excalidraw`, `convertx` | charts, sketches, converting files | A source of Grafana at home has to be allowed first (`raitaro app allow`) |
| `ollama` | language models, with Open WebUI | On the processor, or on an Intel, AMD or NVIDIA card. Its API is on port 11435 |
| `vaultwarden` | passwords | HTTPS; phones want a name and a real certificate |
| `home-assistant` | the smart home | In the home network, but not on the node; Zigbee sticks can be handed over |
| `backup-server` | keeps the backups of another Raitaro | restic's rest-server; what arrives is encrypted |

The logos belong to the projects, see `webdev/logos/README.md`.

A new app is tried with `image/test.sh store-new ID`: it installs the package of the checkout
on the test image in `image/out`, uses it, restarts it and shows how much memory it takes.

**From somebody else.** People send apps as pull requests to the public repository, see
[CONTRIBUTING.md](../CONTRIBUTING.md); `scripts/check-store.sh` runs there by itself. Before the merge:
read the package, look at the images and why it needs what it needs, try it with `store-new`. After it: a shelf
in `SHELVES` and, if it wants one, a translated line (`desk.js`, `i18n-desk.js` and
every file of `lang/`; `webdev/preview.mjs` names what is missing).

## A store of your own

A folder of apps becomes a store that others can add, on any web server:

    raitaro store make my-apps public --name "My Apps" --key store.key

`public` then holds `store.json` (name, time, and each app with its version and the
SHA-256 of its package), its Ed25519 signature `store.json.sig`, and the packages.
People get the address with the key behind it: `https://server/folder#KEY`. In the
desktop it goes into "Other stores", on the console `raitaro store add 'URL#KEY'`.
Without the key in the address the node shows it and asks.

- The node remembers the key; a list signed by another one is refused, and so is one
  that is older than the last. Losing the key means that everybody has to add the
  store again, a stolen one can hand out new versions to everybody.
- The apps run in the same box as every added app. New versions are offered, never
  taken by themselves.
- An app gets them only from the store it was installed from. An id of the image
  cannot be used by a store; if two stores have the same id, the one added first counts.
- In a cluster the list of stores is shared, and each machine fetches them itself,
  every six hours.

## Who can reach it

The `access` of a port in the app.yml is the default. `raitaro app reach <id> lan`
opens all ports of an app to the home network as well, `tailnet` keeps them to the
tailnet; the desktop has the same choice. A port without `access` stays closed. In a
cluster the choice counts on every machine. ThunderHub in the LAN is
`https://<address>:8443`, with a certificate of its own until a real one is pushed.
NWC can be opened, too, but wallets on phones insist on a real certificate.

A real certificate needs a name. `named: NWC_HOST` in the app.yml says which variable
of the `.env` holds it; `raitaro app name nwc nwc.example.com` (or the desktop) sets it
and runs the setup again, in a cluster on every machine. Until then it is the address
of the node, in a cluster the shared one. The DNS entry is up to you. Then put
`fullchain.pem` and `privkey.pem` into a folder and run `sudo install-cert FOLDER`, in a
cluster on every machine that runs the app. NWC links given out before keep the old name.

Under the name Tailscale gives the machine (`https://NAME.TAILNET.ts.net`) the desktop and
the apps with `https` have a real certificate by themselves, if HTTPS certificates are switched on
in the tailnet (admin console, DNS). raitarod asks tailscaled for it (`node/internal/node/tailcert.go`).
Such names stand in the public lists of certificates.

Tailscale needs no auth key: without one, the desktop and `raitaro app status tailscale`
show a link where you let the machine in, in a cluster one per machine. The shared
address of a cluster is not in the tailnet. A name used there gets one A record per
machine; the ones on standby refuse the connection and the client takes the next.

## Kinko Gate in front of an app

`raitaro app gate ID off|session|ask`, or on the app's page; for packages with a web
page. raitarod then answers on the app's port itself (`node/appgate.go`,
`server/appgate.go`) and lets through:

- `session`: a browser that is signed in to the node.
- `ask`: a browser that got an approval for this one app, in Kinko (or another signer
  app) or with the password. It lasts 12 hours.

Everybody else sees the sign-in, which comes from the node, not from the app. The cookie
it hands out opens this app and nothing else. An `http:` page becomes `https:` with a
gate, on the same port. Changing the gate wants a fresh confirmation, like the other
powerful things.

Programs that are no browser cannot pass. Vaultwarden names the paths of the Bitwarden
apps in `gate_free`; the web vault and `/admin` are closed. The phone apps of Immich,
Nextcloud, Jellyfin and Home Assistant need an open gate. The gate asks who is there; it
does not sign anybody in to the app. BTCPay, ThunderHub and LNDg have none (yet): their
fronts are part of the image, and BTCPay's payment pages must stay public.

A browser sends the cookies of a host to all its ports, so raitarod takes its own out of
every request before an app sees it, with or without a gate.

## Graphics cards

`raitaro app devices ID any` (or `nvidia`, `amd`, `intel`) gives an app with `gpu` the
card of the machine it runs on; the choice goes along when the app moves, and a
machine without a card runs it on the processor. Tried: Intel (Jellyfin encodes and
Ollama computes on an Iris Xe). NVIDIA (RTX 20 to 40, the driver is in the image) and
AMD are built in, but nobody has run them on a real card yet. In a VM the card has to
be passed through by the host.

## In a cluster

One record per app in etcd says where it lives; every machine that holds the wallet
brings itself in line (`node/internal/node/place.go`). The app's `cluster:` says
what is possible, the desktop (or `raitaro app place <id> ...`) chooses:

- `follow` -- highly available. Installed on all machines, running on the active
  one, and moving with Lightning. BTCPay, NWC, ThunderHub and Ride The Lightning
  always do that, they need the local wallet.
- `one` -- on one machine you choose. If that one fails the app is off. A BTCPay
  that still has a Postgres of its own (below) is such an app; it pays and receives
  over Lightning only while its machine is the active one.
- `each` -- on as many machines as you like, each with its own data: Fulcrum,
  BlindBit, monitoring, Tailscale.

**Data of a following app.** The standbys look for changes every 30 seconds
(`pull.go`) and fetch only those (`delta.go`): all volumes of a package, the `sync:`
paths and the `shares:` secrets of an app of the image. New files come over while the
app goes on; of large ones only the megabytes that changed. For that last part the app
is paused, so the copy is what a power cut would leave. It is written down as a whole
first and then put in place, so a power cut there cannot leave half of it. If a round
takes long, the next one waits twenty times as long, at most half an hour. A planned
switch stops the app first and copies once more: nothing is lost. **After a sudden
failure what was written since the last copy is missing**, for NWC that is what was
spent of a budget in these seconds.

A standby that never had a complete copy does not begin empty when it has to take
over: the record then says which machine has the data (`from`), and the app waits for it.

**Shared files.** `/data/files` is copied like an app, if the apps that use it follow the
active machine. All of them always live in one place; placing one places the others,
and a new one goes where they are. What a copy replaces or deletes is kept in
`/data/files-trash/DATE` for 30 days. A machine that had files of its own before finds
them in `/data/files-trash/before-the-cluster`.

**BTCPay** keeps its data there (`database:` in its app.yml, `appdb.go`): a payment
counts once the standby has it, too, so a sudden failure loses nothing. Its
containers reach the node's Postgres at 127.0.0.1:5433, where raitarod listens; the
role `btcpay` may open `btcpayserver*` and `nbxplorer*` and no other database. Only
its few files (plugins, uploads) are copied like those of other apps. An
installation from before that keeps the Postgres it brought along and stays on one
machine until `raitaro app migrate btcpay` (or the button in the browser). That
stops BTCPay, copies both databases, compares the number of rows of every table and
starts it again; the old folder `/data/apps/btcpay/postgres` stays. In a cluster it
is done on the active machine. Added apps cannot have a database there yet.

**Another place.** When an app moves from one machine to another its data comes
along: the old machine stops it, the new one fetches everything and only then starts
it (`from` in the record). If the old machine is gone, `--fresh` starts without the
data; what is on the old machine stays there.

The records carry a MAC with a password a witness does not have, and every machine
keeps the newest one it has seen: a witness can neither place an app nor bring back
an old record. An app that ran before the cluster was made gets its record by itself.
The address of a following app is the virtual IP, if there is one.

## Later (kept in mind, not built)

- A database in the replicated Postgres for added apps.
- A real certificate for NWC and ThunderHub without pushing one.
- A grant that may pay, with a budget.
- Candidates: Lightning address / zaps (zapd), LNbits.

## Monitoring

`raitaro app install monitoring` runs node-exporter (9100) and process-exporter
(9256) for a Prometheus on the tailnet. With a Loki push URL in the secrets
(`echo URL | sudo raitaro secret set loki-url`) it also runs Alloy, which sends the
journal there with the node's name as `host` label; install again after
changing the URL.
