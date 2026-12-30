# Raitaro architecture

Status: beta, 2026-12-22. Steps 1 to 5 under Order are built; what is still missing is said
where it belongs, and in [limits.md](limits.md). On mainnet every machine of a cluster confirms real bitcoin itself.

Raitaro is one image that runs as a **VM**, on **bare metal**, and later in a
**container**. It starts as a single node. Power users can join two more
machines and get a node that survives the loss of any one of them.

## Principles

1. **One API.** `raitarod` (Go) is the only thing that changes the node. CLI,
   console menu, web app and AI are clients of it.
2. **A single node is a cluster of one.** Same services, same database, same
   layout. Joining a machine adds a replica, it does not migrate anything.
3. **Funds before uptime.** When it is unclear who may run lnd, nobody does.
4. **State never rolls back.** System updates can be undone, `/data` cannot.
   An old lnd state can lose channel funds.
5. **Works without AI**, without a cloud and without our servers.

## Image

- Debian 13, UEFI, built with mkosi. Pinned package snapshot, signed releases.
- Partitions: ESP, system A, system B, small state partition, data.
- Updates go to the inactive system slot, and fall back if the node is not
  healthy after the reboot.
- Same image for VM (qcow2), bare metal (ISO) and Docker (a VM in a container).

### Updates

An update installs the artifacts of one tested release (`raitaro update DIR`):
the system image and its hash image go to the inactive slot, the slot's
partition IDs are taken from the new root hash, and the boot selection changes
last. A power loss at any point leaves a machine that still boots the old
system; an update that never finished is reported, and running it again
resumes the work. After the reboot the new system proves itself: when it is
not healthy within a few minutes, the machine puts the old system back into
the boot selection and boots it. The state of an update lives on the state
partition, which belongs to no slot.

Two failures reach past this: a boot image the firmware cannot load leaves
the machine at the UEFI shell, because the boot loader does not fall through
to the next image -- automatic recovery there needs firmware boot options of
its own. A slot whose contents no longer match their hash stops at the
initrd's root prompt -- a fallback from there belongs to the initrd.

**Finding and installing them.** Once a day the active machine asks through Tor
for `latest.json` and its signature (`internal/release`, `node/release.go`).
The question is `?v=0.4.0&c=1`: the version that asks, and whether it is a
cluster. No name, no number of the node, no address: Tor takes that away. This
is how RaijinHub knows how many use Raitaro and in which versions; it can be
turned off (`raitaro update count off`, also at the setup), and so can the
question itself. Test networks without a source of their own (regtest) never
ask. The desktop shows word for word what is sent.

The list is signed with the key that signs the boot image, and the image
carries that certificate. A server, or whoever sits on the way, can withhold a
release, not make one; an older list than the last one is refused.

`node/rollout.go` installs it from the desktop (`#/update`) or with `raitaro
update install`, one machine after the other: the witness, the standbys, a
switchover, then the machine that was active. The plan and the state of each
machine are in etcd, so it goes on when the active role moves. The plan has a
MAC, since a witness can write to etcd. Only one machine holds the turn; the
next one begins when the one before is back and healthy. If one fails, it goes
back to its old system and the update stops. The files come through Tor once
and from machine to machine after that (port 7448 inside WireGuard).

An update also brings newer versions of the apps that are part of the image. What
is installed stays as it is until somebody takes them, in the store or with
`raitaro app update ID`: an app that has changed its data may not run on the
system before, so this waits until the new system is there to stay.

### The installer (ISO)

`image/build-installer.sh` puts the release's disk image -- the seed -- onto an
ISO, for a USB stick, a disc or a virtual machine. Its own system is one signed
boot image that runs from memory (2 GB are enough), so the stick is only read.
The screen lists the disks, asks, writes the seed and checks its sum; the sum
lies in the signed part, so nobody can swap the seed on the stick. The first
boot of the disk grows it, adds the state and data partitions, and brings the
machine up. Installing is a copy: a power cut leaves an incomplete copy to run
again, never a broken system. Encryption is not chosen here -- it stays a setup
choice after the first boot. From then on the machine updates itself like any
other; the stick is not needed again.

### Docker

`container/` runs the unchanged image in a small virtual machine inside a
container. A system container would need `--privileged`, the host's kernel and
updates of its own kind. This way everything stays as tested: the sealed
system, the firewall, the A/B update with its way back. The container needs
`/dev/kvm`, `/dev/net/tun` and two network capabilities.

At the first start `start.sh` loads the newest release, checks its signature
with the certificate that is built in, and makes the disk in the volume. After
that it never touches the system: **new versions are installed by Raitaro
itself**, the container goes on running. All ports lead to the machine with the
visitor's address kept, since the firewall decides by it. `docker stop` shuts
the machine down in order. It is for a single node: in a cluster the machines
must reach each other at their own addresses.

### Publishing

`scripts/make-release.sh OUT --key KEY --cert CERT` writes the folder for the
web server from what was built: the parts for updates, the qcow2, the ISO, the
files for Docker, checksums, and the signed list (`latest.json`), which names
them all. `raitaro.iso`, `raitaro.qcow2` and `raitaro-docker.tar.gz` always lead
to the newest version. On the server the list has to change last.

### Login and sudo

The `raitaro` login (the ssh key added at setup) has sudo for what an admin
needs day to day: `journalctl`, `systemctl status` and `systemctl restart`
for the Raitaro units (raitarod, bitcoind, lnd, raitaro-postgres,
raitaro-etcd, tor), `reboot`/`poweroff`, and `raitaro` itself (apps, `raitaro
ln`/`btc`, `wallet import`, `update`: root, but only through raitaro's code and
the image's read-only apps). No shell, no editor, no
`systemctl edit`. The image tests build with the mkosi profile `test`, which
adds full rights through its own sudoers file; the product image does not.

### Disk encryption

Chosen at setup. There is always a recovery key, shown once.

The work happens on the boot after the choice, not during it: the plan lands
on the ESP, and early on the next boot -- before the services that hold `/var`
(journald, the network, time sync) are up -- a unit turns the plain partitions
into LUKS volumes. `/var` cannot be reformatted under a running machine.
This formats `/data`, so there is one try, on that boot only, while the node is
empty: the secrets are deleted before the work begins. If it does not happen, the
plan is dropped, and the status and the desktop say that the disks are not encrypted.

| Mode | Starts alone | Protects against |
|---|---|---|
| off | yes | nothing |
| TPM | yes | a removed or discarded disk |
| TPM + PIN | no | also theft of the whole machine |
| passphrase | no | also theft of the whole machine |

TPM is the suggested mode for cluster members: a machine that waits for a PIN
does not rejoin after a power cut. VMs are tested with swtpm.

### Disks for the data

A machine begins with `/data` on its system disk. `raitaro disks` or the desktop moves
it onto disks of its own (`storage.go`): Linux md as RAID 1, 5, 6 or 10, or a single
disk, which is a RAID 1 with one member so that a mirror can join later. If the system
disk is encrypted, so are the new ones, with a recovery key of their own.

1. The array is made and `/data` copied while everything goes on.
2. A restart: before any service starts, `/data` turns read-only, the rest is
   copied, and the parts that must not be wrong (lnd, Postgres, raitaro, etcd) are read
   again and compared byte by byte.
3. Only then the plan on the EFI partition says `pool`, and the machine restarts once
   more. Whatever goes wrong before that, the old partition stays in charge.

From then on `/data` comes from the pool or not at all. **The old partition is never a
way back**, because an old lnd database can cost channels; it is wiped after ten good
minutes. A missing disk leaves the node running and shows up in the status; `disks
add` fills the gap, `disks replace` swaps a disk while the pool stays whole. In a
cluster each machine has its own disks, and the active one does not restart for this:
switch first. RAID replaces neither a cluster (it does not survive the machine) nor a
backup.

## First start

Splash, then the console: status, menu, QR code. The QR code holds a one-time,
short-lived pairing code. The console also shows the fingerprint of the node's
self-signed certificate, because a browser will warn on the first visit.

The Linux text console has no glyphs for 雷太郎, so the logo belongs in the
graphical splash and the console uses a plain one.

## Web desktop

A rail at the left edge, the home screen with the state and the apps, and windows
that slide out of the rail. Plain files in `node/internal/server/web`, embedded in
`raitarod`; no framework, nothing from outside. All pictures are drawn by
`webdev/art.py`.

A paired browser can do what the setup needs, manage the apps in the store, move the
active role (`switchover`) and set the virtual IP. What copies the wallet to
another machine or takes one away (`cluster init`, `invite`, `join`, `remove`)
works only on the machine itself, as do adding an app of somebody else, updates and
ssh keys: a stolen browser session must not be enough to walk away with the wallet.

**Signing in.** The code on the console always works. Besides it there can be a password
with a code of an authenticator app (TOTP), and Nostr signer apps (`signin.go`,
`signer.go`): the node sends the phone a request over a relay, in the form Kinko Gate
uses, and the phone signs it. The terminal, restarting, and every change of the
sign-in need more than a session: a confirmation with one of these ways or the console
code, good for ten minutes. In a cluster the standbys take over the sessions and the
settings from the active machine. `raitaro signin reset` leaves only the console code.

**Terminal** (`terminal.go`, off at first). A shell as the ssh user, on this machine, on
another one of the cluster (over WireGuard), or ssh to any other, there also with a
certificate of a Kinko Gate. Signing out closes it.

**Where things are** (`layout.js`, `node/desk.go`). Icons (sorted, or free), widgets and
the dock (left, right, bottom; whole edge or centred) are moved by dragging or from
their menus. One small JSON object per node, in a cluster the same on every machine; the
node does not know what is in it. On a phone the dock always lies at the bottom.

**The bell** (`GET /notices`). Each machine writes down what `notify.go` sees, also when
no messages are set up, and what became of installs and updates (the last 100). The
desktop shows those of all machines together.

**Addresses.** In a cluster an app is opened at the virtual IP. A browser in the tailnet
cannot reach that, so it gets the tailnet address of the machine that runs the app
(`SeenFrom`).

`webdev/preview.mjs` shows the desktop without a node, with a simulated cluster,
app installs and failures. The simulation is not part of `raitarod`.

### The Bitcoin and Lightning windows

Both ask only programs of the node (`node/chain.go`, `node/lightning.go`). The
country of a peer comes from a table inside `raitarod` (`webdev/geo.py`: iptoasn,
public domain, updated with the image), so nobody outside learns whom the node
talks to.

lnd runs on the active machine; any other one forwards the action there. What
spends (`pay`, `send`, `open`, `close`, `fund`, `funded`) needs a fresh confirmation like the
terminal, shows the amount and the fee first, and goes on when the page is
closed. "It failed" and "there was no answer" are different messages: after the
second one the money may have moved. The way through the network may cost 1 %,
at least 10 sat. The log names the action, never the amount or the receiver.

**A channel paid for by a hardware wallet** (`node/funding.go`). A Lightning node has
to sign by itself at any hour, so its own keys stay on the machine; but the money
of a channel need not pass through its wallet. `fund` opens the channel with lnd's
PSBT funding and returns the address and the exact amount; `funded` takes the
signed PSBT, and lnd sends the payment only after the peer has signed the way
back. Sent before that, it would be stuck: a PSBT without signatures, with another
amount or for another channel is refused, and a finished transaction is not taken
at all. One channel can wait at a time, for nine and a half minutes, in memory:
after a restart of `raitarod` one starts again. Coins must be SegWit.
The node still needs lnd's reserve in its own wallet, 10000 sat for each channel
and 100000 at most, to raise the fee of a forced closing; that is looked at first.
PSBTs of version 2 (BIP 370) are turned into version 0 for lnd.

**A limit for what lies on-chain** (`node/purse.go`): off until its owner sets an
amount in the Lightning window. Above it the window, the bell and the messages say
so. The message names no amount, and nothing is ever sent by itself.

A channel can carry **an address it pays out to** (`close_address`, upfront
shutdown), set once when it is opened, if the peer supports it; otherwise an
address can be named when it is closed. A forced closing ignores both and pays
to the wallet of the node first.

## High availability

### What is replicated

| Part | Mode | Notes |
|---|---|---|
| bitcoind | active on every node | own chain each, nothing to replicate |
| Fulcrum, BlindBit | active on every node | own index each |
| Postgres | one primary, synchronous standby | managed by Patroni |
| lnd | **one active**, others stopped | all state in Postgres |
| BTCPay, NBXplorer | one active | Postgres, plus a few files to move or sync |
| NWC | one active | keeps budgets in a JSON file today, must move to Postgres |
| etcd | on every voter | votes only, no wallet data |

### One lock decides

lnd can elect a leader through etcd, also with Postgres as its database. We do
not rely on that alone: the election and the database would be two separate
decisions. lnd checks its leadership at an interval of at least one minute, so
an old leader could keep writing for a while after a new one has started.

Instead there is a single decision, Patroni's lock:

- lnd runs only on the machine that holds the Postgres primary, and connects
  only to the Postgres on its own machine.
- A commit counts only once the standby has it, so an old primary cannot commit
  anything new. Only a standby known to be in sync may be promoted.
- **Gate:** lnd reaches the outside only through `raitarod`: peers through a
  SOCKS proxy (outgoing) or raitarod's bridge on 9735 (incoming), bitcoind
  through a proxy that holds back transactions. Nothing lnd sends leaves
  before a majority has confirmed this machine as the active one, in a round
  that started *after* lnd wrote it -- on both sides of a connection. The
  firewall lets lnd reach nothing else.
- When the answer is no, the gate cuts lnd's connections and lnd is killed.
  Without any answer it is stopped after ten seconds.
- A watchdog resets a machine whose Patroni hangs.
- With less than 1 GB left on its data disk the active machine hands over to a
  standby that has room. Postgres does not stop on a full disk, it only refuses
  to write, so nobody else would notice. If it cannot even stop any more, Patroni
  kills it after 30 seconds; what was committed is on the standby.

Why rounds and not a lease with a time limit: a virtual machine that was frozen
does not know that time has passed. The first test used a three-second lease;
after a thaw, the old machine reconnected to a peer within that time with an
old channel state, and the peer closed the channel by force. A round has no
clock: whatever was written before the freeze needs a round that starts after
it, and that round asks the others.

Incoming connections: a peer may dial the node's port 9735. raitarod bridges
it to lnd's loopback listener, and the gate watches lnd's side of it like any
other traffic. A dialled-in connection reaches lnd on the loopback, though, so
a machine that only ever receives cannot pass the peer's real address on to
the others -- the virtual IP under "Reaching the active node" is what makes
inbound connections survive a failover. Not built yet: an onion address for
inbound -- it needs the shared onion keys and that same virtual IP.

### Between the members

WireGuard connects them, with addresses that stay the same when the router hands
out new ones. etcd, Patroni, Postgres and the peer API listen only there. The
firewall lets a witness reach the votes and nothing else, and keeps other
programs on a member (bitcoind, Tor, lnd) away from all of it.

The second member gets no vote until there is a third: two voters are worse than
one, because losing either stops both.

### Sizes

| Setup | Survives | For |
|---|---|---|
| 1 node | nothing (backups only) | everyone |
| 2 nodes + witness | one machine | the sensible start, full + prune is enough |
| 3 nodes | one machine, and still has a standby afterwards | power users |

Two nodes alone cannot tell "the other one is dead" from "the cable is
unplugged". They need a third vote. The **witness** is a tiny etcd voter on any
small machine or VPS. It stores no wallet data, no keys and no macaroons.

It still has to be a machine you trust. Whoever controls a voter can falsify the
votes: stop Lightning, or force switches at bad moments. Settings in etcd that
could run commands are fixed locally on every member, so a voter should not be
able to take over a wallet machine, but that has not been audited. A machine of
your own is the better witness, a rented VPS the weaker one.

Several VMs on one host are fine for testing but are not HA: the host is still
a single point of failure.

### Roles and mixed clusters

Members do not have to be equal. Each one has a chain role, and may or may not
hold the wallet.

| Role | Chain | Can run | Can take over lnd |
|---|---|---|---|
| full | all blocks, txindex | everything | yes |
| prune | chainstate plus recent blocks | bitcoind, lnd, BTCPay, NWC | yes |
| witness | none | etcd vote | no |

Fulcrum and BlindBit need an unpruned node, so they run on full members only.
lnd works on a pruned node and fetches missing old blocks from peers.

| Example | If the full node fails |
|---|---|
| A: 1 full + 1 prune + witness | payments go on, Electrum and Silent Payments are down |
| B: 1 full + 2 prune | same, and a standby is left; no witness needed |
| C: 2 full + 1 prune | everything goes on |

- Voters are always 3 or 5. Further members are added without a vote.
- `raitaro cluster status` says which services have no second home.
- When the preferred node returns it becomes a standby. Moving back is a planned
  switchover, never automatic.
- Every member that can take over lnd holds the hot wallet's keys. On a rented
  VPS the provider could read them, so a VPS should be a witness by default.

### Reaching the active node

- LAN: built -- `raitaro cluster vip ADDR` stores one address for the LAN;
  raitarod puts it on the active machine and announces it, and takes it
  away when the machine stops being active. Wallets should use it.
- Tor: the same onion keys on all members (they are shared), active on one.
  The onion address itself is not built yet -- it needs that virtual IP.
- Public: a VPS proxy with health checks picks the active node. Not built.
- Wallets and peers keep the same node ID, certificate and macaroons: the
  certificate is shared across the members, so the fingerprint a wallet
  learned stays the one on every machine.

### Operation

- `raitaro cluster init | invite | join | status | switchover | remove`.
  `join` takes a one-time code from an existing member. The code also pins that
  member's certificate, so the wallet's keys cannot be read on the way.
- Rolling updates (see Updates): the witness and the standbys first, then a
  planned switchover, then the old active node. Never two machines at once.
- Secrets travel only between members, never to a witness.
- Restoring a VM snapshot of a member: it must rejoin as a fresh standby and
  never come back as primary.

### HA is not a backup

Replication copies mistakes too. Every size also needs the seed on paper,
static channel backups stored elsewhere, and ideally a watchtower.

### Must pass before mainnet

Run on regtest/signet, repeatedly, with payments in flight:

- power off the active node; kill lnd, Postgres or etcd on it
- cut the active node off from the others, and cut off only the witness
- freeze the active VM for five minutes, then resume it
- fill the data disk; move the clock
- restore an old snapshot of a member
- update all nodes while payments run
- fail over from a full to a prune member and back
- lose all members, then recover from seed and `channel.backup`

Pass means: never two lnd writing, no lost channel update, no force close.
Failover time gets measured, not promised.

## Choices

The user decides, Raitaro suggests. Every part that has alternatives has a
default that we test in every release; the others are offered with what they
need and what they cost. Chosen at setup, changeable later.

| Part | Default | Alternatives |
|---|---|---|
| Bitcoin node | Bitcoin Core, tested version | an older tested Core line, an own version, later our own build |
| Lightning | lnd | Core Lightning |
| Electrum server | Fulcrum | electrs, ElectrumX, none, a server elsewhere |
| Blocks | full | prune (see Roles) |

What the alternatives need (checked against their documentation, 2026-12):

| Electrum server | Needs | Notes |
|---|---|---|
| Fulcrum | full node, txindex | fast, most disk |
| electrs | full node, no txindex | small index, slower for big wallets |
| ElectrumX | full node, txindex | |
| none / elsewhere | nothing | the only way on a prune node |

The setup offers only what fits: a prune node gets no Electrum server of its
own, and txindex is switched on only when the chosen server needs it.

### Lightning: lnd or Core Lightning

Core Lightning fits the same design (its documentation, 2026-12): it can keep
its whole state in Postgres and asks for synchronous replication, like lnd.
Since v25.12 a new node starts from a 12-word BIP39 phrase, so the setup flow
with confirmed words stays the same. Differences that matter here:

- The key lives in a file (`hsm_secret`) next to the database; members get it
  like lnd's certificate, when they join.
- Its official release build has Postgres support, so Raitaro ships that build
  (checked against the signatures of its developers) and compiles nothing.
- **It does not lock its database.** Two instances on one database both start and
  both write. Only the gate and the lease keep a second one from running.
- `emergency.recover` (the channel backup) lies next to the key and is written
  anew from the database at every start on another machine.
- It cannot move from its default SQLite to Postgres later. As with lnd,
  Raitaro starts on Postgres.
- Apps differ: BTCPay and our NWC app work with both, ThunderHub and LNDg only
  with lnd, Ride The Lightning is offered with Core Lightning. Apps connect
  differently: each gets a rune of its own (instead of a macaroon) that allows
  only the calls it needs.

The choice is made once, when the wallet is created. Channels cannot move from
one to the other: switching means closing them and starting a new wallet. In a
cluster all members that hold the wallet run the same one, because they share
the database. The gate works for both: it sits between the program and the network.

### Versions

- Each part has a **tested version**, pinned in the release. That is the
  default, and the only one updates install by themselves.
- The user may pick another version from a short list that we have tested too,
  for example the previous Core line.
- **Own version:** any other release, at the user's risk. It still has to pass
  the same signature check against the project's own signers (for Core the
  guix.sigs builder keys), never just a download.
- **Our own build:** if we ever build a node ourselves, it becomes one more
  entry in the same list, with its own signers and tests. Nothing else changes.
- Going back to an older version is refused if the newer one has already
  changed the data format; Raitaro says so before switching.

### In a cluster

Each member chooses for itself: one may run the current Core with Fulcrum,
another an older Core line without an Electrum server. lnd only needs a node it can talk to. Lightning is
the exception, see above. Two more limits:

- A chain can only be copied from a member with the same software line, see
  Copying. Otherwise the new member syncs on its own.
- An Electrum server is per machine. Wallets should point at one that does not
  move, or at all of them.

### How it is built

Every choice is an app in the format of [apps.md](apps.md): what it needs
(`needs: bitcoind, txindex, full`), which ports, which secrets, and a recipe to
fetch and verify it. The default ones are part of the image, the others are
downloaded when chosen. `raitaro use bitcoin core-31`, `raitaro use
electrum electrs` and the same on the setup page.

## Copying: how a new member gets its data

Each kind of data has its own way. A member is never made by cloning the disk or
VM of another: two machines with one identity are what the lock must prevent.

**Wallet and app data** (Postgres): a base backup from the primary, then
streaming. Automatic on `join` and while the primary keeps running.

**Chain:**

| New member | Way | Trust |
|---|---|---|
| any | normal sync, with our full node as a LAN peer | validates everything itself |
| prune or full, fast | UTXO snapshot from our full node (`dumptxoutset rollback` / `loadtxoutset`) | Core checks it against a hash in its source, and validates history in the background |
| full, fastest | copy of a full member's chain files | trusts that member |
| full from a prune member | not possible, the old blocks are gone | |

Rules for the file copy:

- Source is a standby with bitcoind stopped, not the active node.
- Same Core version line and same index settings on both sides.
- Copy `blocks/` (including `xor.dat`), `chainstate/` and `indexes/` together.
- Leave out wallets, onion and I2P keys, `peers.dat`, `settings.json`, the cookie.

Snapshots load only at heights built into Core; 32.1 knows up to 965,000. The
rest is synced normally. During background validation a second chainstate needs
extra space, and txindex is complete only after that.

## Backup

| Data | How | Restore |
|---|---|---|
| lnd seed | on paper, by the user | on-chain funds |
| channels | `channel.backup`, sent off the node at every change | **closes** the channels and returns the funds |
| lnd database | replicated, **not offered as a restorable backup** | see below |
| BTCPay, NWC | encrypted dump, daily | normal restore; NWC links come back paused |
| config, secrets, cluster info | encrypted, at every change | normal restore |
| chain, indexes | not backed up | sync or copy again |

**Never restore an old lnd database.** It may contain revoked channel states, and
publishing one lets the peer take the whole channel balance. If all members are
lost, the way back is seed plus `channel.backup`. Peers have to cooperate for
that, so it is the last resort, and HA exists to avoid it.

NWC links come back paused because an old dump does not know what was already
spent from a budget.

Targets: a disk, a network share (SMB), SFTP, S3, another Raitaro (its app Backup
Server). At least one should be outside the house. Everything is encrypted on the node
before it leaves (restic); the key is shown when the first target is added and
belongs on paper next to the seed.

**How it runs** (`backup.go`). Every night after three, on each machine for the apps
that live on it; the active one also takes the settings, the shared files and what
follows it. An app is read twice: once while it goes on, then paused for the moment in
which the rest is read. Databases in the node's Postgres are dumped. `channel.backup`
goes out within a minute of every change. 7 daily, 4 weekly and 6 monthly rounds are
kept. Once a week a part is read back and the settings are restored into a folder that
goes away again. Two days without a backup, or two weeks without a check, show up in
the status. A disk belongs to the machine it is plugged into: only that one uses it.

**Getting something back.** `raitaro backup restore TARGET APP`: the app stops, its
data of now goes to `/data/restored/before-DATE`, the old one takes its place. NWC links
come back paused (`raitaro nwc resume ID`). The shared files come into a new folder
next to the present ones, the settings of the node into `/data/restored`, to look at.

**A new machine after a loss.** Set it up, `raitaro backup add ... --key`, `raitaro backup
restore TARGET channels`, `raitaro wallet restore /data/restored/.../channel.backup` with
the 24 words; then install the apps and restore each.

## Messages

`notify.go`. When something is wrong the node writes to its owner: an encrypted
Nostr message (NIP-17) to an npub, and/or a POST of the text to an address (ntfy or
any webhook). The settings and the key the messages come from belong to the cluster.
Every machine with data tells of its own problems (the list `raitaro status` shows,
and apps that do not stay up), the active one also of members it cannot reach, and a
machine says so when it became the active one. A problem is told after three minutes,
once, and its end after three more; a restart is no news. A machine that lost the
network or the power tells nothing itself: in a cluster the others do, a single node
needs a watch from outside.

    raitaro notify npub npub1...      raitaro notify url https://ntfy.sh/...
    raitaro notify test               raitaro notify off

## AI

An MCP server on top of `raitarod`, with any model, local or by API key.

- Reading is free. Changes need a confirmation on the phone (Kinko).
- Payments go only through NWC budgets.
- Seed, keys and macaroons are never available to it.
- Logs, invoice memos and node aliases are written by strangers: data, never
  instructions.

## Reference projects

Umbrel is PolyForm Noncommercial: look, do not copy code. StartOS and RaspiBlitz
are MIT: reuse is possible with their notice.

## Order

1. Image with the final disk layout, `raitarod`, console and QR code, one node,
   lnd on Postgres, signet.
2. Cluster: three test VMs, then two plus witness, and the failure tests above.
3. Web setup: full/prune, choices (node software, Electrum server, versions),
   wallet, backup, cluster join.
4. LUKS/TPM modes and the installer.
5. App store and MCP.
6. Docker.

## Watchtower

Each lnd backs its channel states up to watchtowers (`wtclient.active`, on in
every image since 0.2.8; towers with `raitaro ln wtclient add`). Until there is
a second machine, a node can use public altruist towers. `raitaro use
watchtower ZONES` runs lnd's tower on a node for other nodes (port 9911).

Planned with the second machine: our own towers, and a tower must also run as
**an instance of its own with only what it needs**, so it fits the smallest
VM: no bitcoind with the full chain, no Postgres, no apps -- lnd as tower only
(watchtower server, wtclient off, no channels, no wallet funds) on a light
chain backend (neutrino, or a remote bitcoind of the cluster over the
tailnet), Tor and the tailnet. A setup choice like "role: watchtower" next to
full and prune, with its own small disk layout. A tower must run on another
machine than the nodes it watches: one that fails with the node protects
nothing.

## Open questions

- lnd on Postgres for small machines too (simple, one path), or bbolt/SQLite
  there? lndinit only migrates from bbolt, so SQLite to Postgres is a dead end.
  Needs a benchmark.
- Members in different homes: every channel update waits for the round trip to
  the standby. Measure before supporting it.
- An lnd that ran with bbolt (the live node of the old line) moves in with
  `raitaro wallet import DIR --old-node-is-off`: lndinit copies its databases
  into Postgres, lnd moves invoices and payments into native SQL tables on its
  first start, and the node keeps its key, channels, TLS certificate and
  macaroons (image/test/import.py). The old lnd must never run again.
