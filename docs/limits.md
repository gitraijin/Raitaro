# Decisions you make once

Raitaro lets you choose, and suggests a default for everything (see
[architecture.md](architecture.md#choices)). A few things cannot be undone
later, or only at a cost. They are shown again at the moment you choose.

## Network

- **Signet is the default and the tested path.** Its coins have no value; a
  mistake costs nothing.
- **Mainnet takes real bitcoin and needs an explicit confirmation**
  (`--accept-test-build`, or the checkbox in the web setup). It is still a
  test build: keep the amounts small -- first a full node that syncs, then a
  new wallet, then one small channel. Nothing here is proven at scale yet.

## Lightning

- **lnd or Core Lightning is chosen once, with the wallet.** Channels cannot
  move from one to the other. Switching means closing all channels and starting
  a new wallet.
- **In a cluster, every machine that holds the wallet runs the same Lightning
  software.** They share one database.
- **Alias, smallest channel and keysend belong to one machine**, not to the
  cluster. Set them on every machine that can take over Lightning, or they change
  with a switchover.
- **Never put an old Lightning database back.** It can contain channel states
  that are no longer valid, and publishing one lets the other side take the whole
  channel. After a total loss the way back is the seed plus the channel backup.
  That closes every channel and returns the money on-chain, as far as the other
  sides cooperate. Raitaro offers no other restore for this.
- **A hardware wallet can pay for a channel and receive what is paid out, it cannot
  run the node.** lnd has to sign at any time, so the keys of the channels are on
  the node. What is in a channel is only as safe as the machine.
- **A forced closing pays to the node first**, also when the channel has an
  address it pays out to. From there it has to be sent on.
- The Lightning database is Postgres from the start, also on a single machine.
  Core Lightning cannot move to Postgres later.

- **Core Lightning is new here.** It shows received coins only after one
  confirmation, looks for new blocks every 30 seconds, and wants 25,000 sat of its
  own on-chain before a hardware wallet can pay for a channel. ThunderHub and
  LNDg work only with lnd; for Core Lightning there is Ride The Lightning.
- **BTCPay and private channels:** a shop on a node that has only private channels must
  turn on "Include hop hints for private channels in the Lightning invoice" in its
  Lightning settings, or nobody finds the way to pay.
- **After a forced closing a new channel with the same lnd peer may fail** for a long
  time: the peer keeps asking for a channel Core Lightning does not know, and that ends
  the connection. Channels with other peers are not affected.
- **Core Lightning remembers failed payments by the time of day.** If one fails while
  the clock is ahead, and the clock is then set right, it can refuse payments of that
  size or more until that time has come.
- **Restoring a Core Lightning wallet** takes its 12 words, the channel backup and
  a scan of the blocks since the first wallet of this kind could exist. A prune
  node asks its peers for the blocks it no longer has, which takes longer.
- **Core Lightning on a prune node pays with a map from the image.** It checks other
  people's channels in blocks such a node no longer has. Each image brings a checked
  map of the network, taken over once at the next start; newer channels it checks
  itself as long as their blocks are there. With an old image, or on a machine that
  was standby for weeks, some ways are missing. Receiving does not need the map.
- **lnd on a prune node does not check other people's channels** (`routing.assumechanvalid`):
  it would need the old block of each. Its map of the network is complete after about
  half an hour, but holds some closed channels too, so a payment can take another try.
  The node's own channels are watched on the chain as everywhere. A full node checks all.

## Blocks

- **A prune node cannot become a full node by itself.** The old blocks are gone;
  it has to download the chain again.
- **A prune node has no Electrum server of its own.** Every Electrum server
  needs all blocks. Wallets can use one on another machine.
- A chain can only be copied between machines with the same node software line.
  Otherwise the new machine syncs on its own.
- **A full mainnet node needs at least 1000 GB.** The chain fills the disk,
  and the database of the wallet lives on it too; the setup refuses a smaller
  disk. Signet has no such minimum.

## Versions

- **Going back to an older version is refused** once a newer one has changed the
  data format. Raitaro says so before you update.
- Only the version we tested is updated automatically. Other versions are your
  choice and your risk, and still need valid signatures.

- **A standby takes over even if its bitcoind is still syncing.** The database is
  safe there, but Lightning waits until the sync is done. Until a new machine has
  caught up, do not restart the active one, or switch back afterwards.
- **Free blocks are given back once a week** (`fstrim.timer`), to an SSD or to the host
  of a virtual machine; there the disk of the machine has to pass it on (`discard=unmap`
  in QEMU). An encrypted disk does not: which blocks are free would show from outside.
- **Disk encryption gets one try**, on the first restart after the setup. If it fails, the
  node stays plain and the desktop says so. Up to 0.5.7 it could fail without a word, and
  the next restart then erased the data: update such a node directly, without a restart before.
- **A machine needs a disk of at least 24 GB**, a witness too: two copies of the
  system, logs and data. With less it stops at the first boot.

## Cluster

- **Every machine that can take over Lightning holds the wallet's keys.** On a
  rented server the provider could read them.
- **A witness holds no keys, but it has to be trusted.** Whoever controls it can
  stop Lightning or force switches at bad moments. A small machine of your own is
  the better witness.
- Two machines alone cannot fail over. It takes three; one may be a witness.
- **A machine is never copied to make another one.** Two machines with one
  identity are exactly what the cluster prevents. New machines join with an
  invitation.
- **A cluster on mainnet is new.** Two test clusters, one with lnd and
  one with Core Lightning, have paid, been paid, updated and switched over there for a
  few days; only single nodes have run for long. Every machine that joins confirms
  real bitcoin itself (`--accept-test-build`). Keep the amounts small.

- **The clock has to be right.** Raitaro sets it from the network. If it is two
  hours ahead, lnd takes the chain for outdated and waits until the clock is
  right again.
- **An app that moves with Lightning can lose its last 30 seconds** when the active
  machine fails without warning. A planned switch loses nothing. BTCPay loses
  nothing either way, its data is in the replicated database; only a plugin or a
  picture uploaded in those seconds can be missing.

## Apps

- **An app is somebody else's program**, also one that comes with Raitaro. It has no root and only
  what the store shows under "What it may do", but it shares the kernel with your
  node.
- **The shared files are one folder.** Files, Immich and Jellyfin see the same one, so
  they always live in one place. Highly available, the standby has a copy that is
  seconds to half an hour old, depending on how much there is; what a copy replaces
  or deletes stays in `/data/files-trash` for 30 days. When the apps move to a chosen
  machine that has files of its own, both are put together: the newer file wins, and
  something deleted on one of them can come back.
- **A first copy takes its time.** Until it is complete, the other machine cannot take
  over that app. If the active one fails before, the app waits for it to come back
  instead of beginning empty (or starts without the data, if you say so).
- **An app with internet can send out what it sees.** The proxy keeps it away from the
  home network and the node, not from the rest of the world.

## Backups

- Replication is not a backup: it copies mistakes too. Seed on paper and the
  channel backup stored elsewhere are needed at every size.
