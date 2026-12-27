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
- **A cluster is signet-only in this test build.** Inviting and joining
  refuse mainnet: HA has not been tested on mainnet, and a machine that
  joins takes the cluster's network after its own setup was checked.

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
