// Package api holds the types raitarod and its clients exchange.
package api

const Socket = "/run/raitaro/api.sock"

// Setup is what the user chooses once, when the node is new. The choices can
// change later (raitaro use), except the lightning one once the wallet exists.
type Setup struct {
	Name      string `json:"name"`
	Network   string `json:"network"`          // signet (regtest for tests) or mainnet
	Chain     string `json:"chain"`            // full or prune
	PruneGB   int    `json:"prune_gb"`         // blocks kept by a prune node
	Bitcoin   string `json:"bitcoin"`          // core-32 (the tested version), core-31 (older tested line) or own
	Lightning string `json:"lightning"`        // lnd (the tested one) or cln
	Electrum  string `json:"electrum"`         // fulcrum, electrs, electrumx, none or external
	Wallet    bool   `json:"wallet,omitempty"` // made with the confirmed words; fixes the lightning choice

	// Mainnet is real bitcoin on a test build. It needs the explicit
	// confirmation this flag carries: --accept-test-build on the command
	// line, the checkbox in the web setup.
	AcceptTestBuild bool `json:"accept_test_build,omitempty"`

	// NoCount: ask for new versions without saying which one this node has.
	NoCount bool `json:"no_count,omitempty"`

	// Disk encryption: off (the plain machine), tpm, tpm-pin or passphrase.
	// The pass and the pin arrive with the setup and are not stored.
	Encrypt     string `json:"encrypt,omitempty"`
	EncryptPass string `json:"encrypt_pass,omitempty"`
	EncryptPin  string `json:"encrypt_pin,omitempty"`

	// Lightning on the network, set later with raitaro use:
	// Alias is lnd's alias when it should differ from the node's name (the
	// name is also the tailnet hostname, which must be a DNS label).
	// ExternalIPs are the host:port addresses lnd announces, for a node that
	// peers reach through a forwarded port; empty announces none.
	// LndRest says who may reach lnd's REST port 8080, as access zones like
	// an app port ("tailnet", "lan,tailnet"); empty keeps it on loopback.
	// MinChannel is the smallest channel, in sats, a peer may open to this
	// node (lnd's minchansize); 0 keeps lnd's default.
	// Keysend lets the node receive spontaneous payments without an invoice
	// (lnd's accept-keysend and accept-amp); off by default, as in lnd.
	Alias       string   `json:"alias,omitempty"`
	ExternalIPs []string `json:"external_ips,omitempty"`
	LndRest     string   `json:"lnd_rest,omitempty"`
	MinChannel  int64    `json:"min_channel,omitempty"`
	Keysend     bool     `json:"keysend,omitempty"`
	// Watchtower runs lnd's watchtower server on port 9911 for the given
	// access zones (like LndRest), so other nodes -- the other machines of
	// a cluster, a friend's node -- can back their channel states up here.
	// Empty: no tower. The node's own wtclient needs a tower elsewhere.
	Watchtower string `json:"watchtower,omitempty"`
}

// SetupReply is what the setup leaves behind: the encryption that was applied
// and the recovery key -- shown once, stored nowhere as text.
type SetupReply struct {
	Encrypt     string `json:"encrypt,omitempty"`
	RecoveryKey string `json:"recovery_key,omitempty"`
}

type Service struct {
	Name  string `json:"name"`
	State string `json:"state"` // active, activating, inactive, failed
}

type Bitcoin struct {
	Ready    bool    `json:"ready"`
	Detail   string  `json:"detail,omitempty"` // why it is not ready
	Blocks   int64   `json:"blocks"`
	Headers  int64   `json:"headers"`
	Progress float64 `json:"progress"` // 0..1
	Syncing  bool    `json:"syncing"`
	Pruned   bool    `json:"pruned"`
	Size     int64   `json:"size"`
	Peers    int     `json:"peers"`
}

type Lightning struct {
	// waiting, no-wallet, locked, starting, ready, standby
	State    string `json:"state"`
	Alias    string `json:"alias,omitempty"`
	Pubkey   string `json:"pubkey,omitempty"`
	Synced   bool   `json:"synced"`
	Channels int    `json:"channels"`
	Peers    int    `json:"peers"`
}

// Chain is what the Bitcoin window shows.
type Chain struct {
	Height     int64          `json:"height"`
	Difficulty float64        `json:"difficulty"`
	Hashrate   float64        `json:"hashrate"` // per second
	Retarget   *Retarget      `json:"retarget,omitempty"`
	Halving    int64          `json:"halving"` // blocks until then
	Blocks     []Block        `json:"blocks"`  // the newest first
	Mempool    Mempool        `json:"mempool"`
	Fees       Fees           `json:"fees"`
	In         int            `json:"in"`
	Out        int            `json:"out"`
	Networks   map[string]int `json:"networks"`
	Countries  map[string]int `json:"countries"`
}

type Retarget struct {
	Left   int64    `json:"left"`
	Done   float64  `json:"done"`             // 0..1 of the period
	Change *float64 `json:"change,omitempty"` // .02 is 2 % more
	At     int64    `json:"at,omitempty"`
}

type Block struct {
	Height   int64   `json:"height"`
	Hash     string  `json:"hash"`
	Previous string  `json:"-"`
	Time     int64   `json:"time"`
	Txs      int64   `json:"txs"`
	Size     int64   `json:"size"`
	Weight   int64   `json:"weight"`
	Fees     int64   `json:"fees"` // sat
	Reward   int64   `json:"reward"`
	FeeRate  float64 `json:"fee_rate"` // sat/vB, the middle one
	Miner    string  `json:"miner,omitempty"`
}

type Mempool struct {
	Txs  int64 `json:"txs"`
	Size int64 `json:"size"` // vB
}

// Fees in sat/vB.
type Fees struct {
	Fast float64 `json:"fast"`
	Hour float64 `json:"hour"`
	Day  float64 `json:"day"`
}

// LightningView is what the Lightning window shows. Amounts are in sat.
type LightningView struct {
	Alias       string           `json:"alias"`
	Pubkey      string           `json:"pubkey"`
	URIs        []string         `json:"uris"`
	Synced      bool             `json:"synced"`
	Chain       int64            `json:"chain"`
	Unconfirmed int64            `json:"unconfirmed"`
	Reserved    int64            `json:"reserved"` // stays there for the channels
	Local       int64            `json:"local"`    // can be sent
	Remote      int64            `json:"remote"`   // can be received
	Idle        int64            `json:"idle"`     // in channels whose peer is away
	Pending     int64            `json:"pending"`  // in channels that open or close
	Channels    []Channel        `json:"channels"`
	History     []LightningEntry `json:"history"`
	Funding     *Funding         `json:"funding,omitempty"`
	Limit       PurseLimit       `json:"limit"`
	Fees        Fees             `json:"fees"`
}

// PurseLimit: with more than this on-chain, the owner gets a hint.
type PurseLimit struct {
	On   bool  `json:"on"`
	Sats int64 `json:"sats"`
}

// Funding is a channel that waits for a payment from another wallet.
type Funding struct {
	ID      string `json:"id"`
	Peer    string `json:"peer"`
	Alias   string `json:"alias"`
	Address string `json:"address"`
	Amount  int64  `json:"amount"`
	PayTo   string `json:"pay_to,omitempty"`
	Until   int64  `json:"until"`
}

type Channel struct {
	State     string `json:"state"` // open, opening, closing, forced
	Point     string `json:"point"`
	Peer      string `json:"peer"`
	Alias     string `json:"alias"`
	Capacity  int64  `json:"capacity"`
	Local     int64  `json:"local"`
	Remote    int64  `json:"remote"`
	Unsettled int64  `json:"unsettled,omitempty"`
	Sent      int64  `json:"sent,omitempty"`
	Received  int64  `json:"received,omitempty"`
	Active    bool   `json:"active"`
	Private   bool   `json:"private,omitempty"`
	Mine      bool   `json:"mine,omitempty"`   // opened here
	PayTo     string `json:"pay_to,omitempty"` // where the money goes when it is closed
	Closing   string `json:"closing,omitempty"`
	Blocks    int64  `json:"blocks,omitempty"` // until the money is free again
}

type LightningEntry struct {
	Kind    string `json:"kind"` // pay, invoice, chain
	ID      string `json:"id"`
	At      int64  `json:"at"`
	Amount  int64  `json:"amount"`
	Fee     int64  `json:"fee,omitempty"`
	Text    string `json:"text,omitempty"`
	Waiting bool   `json:"waiting,omitempty"`
}

type LightningRequest struct {
	Text    string  `json:"text,omitempty"` // an invoice, or what a new one is for
	Hash    string  `json:"hash,omitempty"`
	Address string  `json:"address,omitempty"`
	Amount  int64   `json:"amount,omitempty"`
	All     bool    `json:"all,omitempty"`
	Rate    float64 `json:"rate,omitempty"` // sat/vB
	Peer    string  `json:"peer,omitempty"`
	Private bool    `json:"private,omitempty"`
	Point   string  `json:"point,omitempty"`
	Force   bool    `json:"force,omitempty"`
	QR      string  `json:"qr,omitempty"`
	PSBT    string  `json:"psbt,omitempty"` // signed, not sent
	On      bool    `json:"on,omitempty"`   // the limit
}

type Invoice struct {
	Request string `json:"request"`
	Hash    string `json:"hash"`
	To      string `json:"to"`
	Text    string `json:"text,omitempty"`
	Amount  int64  `json:"amount"` // 0: the payer decides
	MaxFee  int64  `json:"max_fee"`
	Expired bool   `json:"expired,omitempty"`
}

type Status struct {
	Version     string    `json:"version"`
	Configured  bool      `json:"configured"`
	Setup       *Setup    `json:"setup,omitempty"`
	Uptime      int64     `json:"uptime"`
	Addresses   []string  `json:"addresses"`
	TailnetName string    `json:"tailnet_name,omitempty"` // has a real certificate, from Tailscale
	Fingerprint string    `json:"fingerprint"`
	DataReady   bool      `json:"data_ready"`
	DiskTotal   uint64    `json:"disk_total"`
	DiskFree    uint64    `json:"disk_free"`
	Services    []Service `json:"services"`
	Bitcoin     Bitcoin   `json:"bitcoin"`
	Lightning   Lightning `json:"lightning"`
	Cluster     *Cluster  `json:"cluster,omitempty"`
	Problems    []string  `json:"problems"`
}

type Member struct {
	Name   string `json:"name"`
	ID     string `json:"id"`
	Role   string `json:"role"` // full, prune, witness
	Self   bool   `json:"self"`
	Online bool   `json:"online"`
	Active bool   `json:"active"`
	InSync bool   `json:"in_sync"` // could take over right now
	Voter  bool   `json:"voter"`
}

type Cluster struct {
	Active   string   `json:"active"` // name of the active machine
	Majority bool     `json:"majority"`
	Members  []Member `json:"members"`
	Vip      string   `json:"vip,omitempty"` // the virtual IP; it follows the active machine
	Warnings []string `json:"warnings"`
}

type Invite struct {
	Code    string `json:"code"`
	Expires int64  `json:"expires"`
}

// Join: Setup says what the new machine becomes; Chain may also be "witness".
type Join struct {
	Code  string `json:"code"`
	Setup Setup  `json:"setup"`
}

type Target struct {
	Name string `json:"name"`
}

// App is an app of the image as the web shows it.
type App struct {
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	Version     string      `json:"version"`
	Description string      `json:"description"`
	Needs       []string    `json:"needs"` // bitcoind, lnd, full (every block)
	Installed   bool        `json:"installed"`
	Running     bool        `json:"running"`
	Open        string      `json:"open,omitempty"`    // its web page; {host} is this node
	Blocked     string      `json:"blocked,omitempty"` // why it cannot be installed: witness, full, wallet
	Ports       []AppPort   `json:"ports"`
	Asks        []AppSecret `json:"asks"`
	Job         *AppJob     `json:"job,omitempty"`
	Failing     bool        `json:"failing,omitempty"` // it runs, but its containers keep crashing
	Half        bool        `json:"-"`                 // only some of its containers were started
	Added       bool        `json:"added,omitempty"`   // a package somebody added, not part of the image
	Author      string      `json:"author,omitempty"`
	Shipped     bool        `json:"shipped,omitempty"` // a package that came with the image
	Update      string      `json:"update,omitempty"`  // the newer version the image (or its store) has of it
	Store       string      `json:"store,omitempty"`   // the store of somebody else it comes from
	StoreName   string      `json:"store_name,omitempty"`
	User        string      `json:"user,omitempty"`     // sign in as
	Password    bool        `json:"password,omitempty"` // the node made one up; it has a call of its own
	Allow       []string    `json:"allow"`              // with "internet": addresses in the LAN it may reach, too
	Migrate     bool        `json:"migrate,omitempty"`  // it brought a database of its own, which can move into the node's

	Devices  string   `json:"devices,omitempty"` // what it may use of a graphics card and USB sticks
	Gate     string   `json:"gate,omitempty"`    // who raitarod lets in: "" everybody, session or ask
	CanGate  bool     `json:"can_gate,omitempty"`
	Found    []Device `json:"found,omitempty"`     // what of that this machine has
	HostName string   `json:"host_name,omitempty"` // the name it is reached by, for apps that can have one
	Named    bool     `json:"named,omitempty"`
	TLS      *AppTLS  `json:"tls,omitempty"`
	Login    string   `json:"login,omitempty"` // a page where the user lets it in (Tailscale)
	Copy     *AppCopy `json:"copy,omitempty"`  // on a standby

	// In a cluster, see node/place.go.
	Cluster string     `json:"cluster,omitempty"` // each, one or follow: how it can live there
	Safe    bool       `json:"safe,omitempty"`    // its data is in the replicated database
	Mode    string     `json:"mode,omitempty"`    // follow (the active machine) or on (chosen machines)
	Host    string     `json:"host,omitempty"`    // {host} in Open, when it is not this machine
	Tailnet string     `json:"tailnet,omitempty"` // of the machine it runs on
	Here    bool       `json:"here,omitempty"`    // that is this one
	Places  []AppPlace `json:"places,omitempty"`
}

// Device is a graphics card (nvidia, amd, intel) or, as "serial", USB sticks.
type Device struct {
	Kind  string `json:"kind"`
	Ready bool   `json:"ready"` // there is a driver for it
}

// Storage are the disks of one machine.
type Storage struct {
	ID      string      `json:"id"`
	Name    string      `json:"name"`
	Self    bool        `json:"self"`
	Offline bool        `json:"offline,omitempty"`
	Disks   []Disk      `json:"disks"`
	Pool    *Pool       `json:"pool,omitempty"` // the disks /data is on, or moves to
	Plan    string      `json:"plan,omitempty"` // copy, move or pool; "" while /data is on the system disk
	Offers  []RaidOffer `json:"offers"`         // what the free disks are enough for
	Job     *StorageJob `json:"job,omitempty"`
	Total   uint64      `json:"total"`
	Free    uint64      `json:"free"`
	Error   string      `json:"error,omitempty"`
}

type Disk struct {
	Name        string `json:"name"`
	Model       string `json:"model"`
	Serial      string `json:"serial"`
	Bus         string `json:"bus"`
	Size        uint64 `json:"size"`
	Spinning    bool   `json:"spinning"`
	Removable   bool   `json:"removable,omitempty"`
	Use         string `json:"use"`           // system, pool, used or "" (free)
	Old         string `json:"old,omitempty"` // what is on a free one
	Health      string `json:"health"`        // ok, worn, failing or "" (it does not say)
	Temperature int    `json:"temperature,omitempty"`
	Hours       int    `json:"hours,omitempty"`
	Worn        int    `json:"worn,omitempty"` // percent of the life of an SSD
	Bad         int64  `json:"bad,omitempty"`  // sectors
}

type Pool struct {
	Level     string  `json:"level"`
	State     string  `json:"state"` // ok, degraded or failed
	Disks     int     `json:"disks"`
	Missing   int     `json:"missing"`
	Size      uint64  `json:"size"`
	Doing     string  `json:"doing,omitempty"` // resync, recover, reshape, check
	Progress  float64 `json:"progress"`
	Encrypted bool    `json:"encrypted"`
}

type RaidOffer struct {
	Level string `json:"level"`
	Min   int    `json:"min"`
}

type StorageJob struct {
	Phase    string  `json:"phase"` // prepare, copy, ready, sync, ...
	Progress float64 `json:"progress"`
	Error    string  `json:"error,omitempty"`
}

// StorageRequest: create (level, disks), add (a disk), replace (old, a disk).
type StorageRequest struct {
	Level    string   `json:"level,omitempty"`
	Disks    []string `json:"disks,omitempty"`
	Old      string   `json:"old,omitempty"`
	Recovery string   `json:"recovery,omitempty"` // between raitarod and its job only
}

// StorageStarted: the key to write down, if the new disks are encrypted.
type StorageStarted struct {
	Recovery string `json:"recovery,omitempty"`
}

// Notify is where messages go when something is wrong.
type Notify struct {
	Npub string `json:"npub"`
	URL  string `json:"url"`
	From string `json:"from,omitempty"` // the npub of the node, only in answers
}

// Notice is something that happened, for the bell of the desktop.
type Notice struct {
	At      int64  `json:"at"`
	Kind    string `json:"kind"` // trouble, over, active, app-done or app-failed
	Text    string `json:"text,omitempty"`
	App     string `json:"app,omitempty"`
	Action  string `json:"action,omitempty"`
	Machine string `json:"machine,omitempty"`
}

// BackupTarget is a place for the backups. The meaning of address and path:
// disk (the file system), sftp (host[:port], folder), smb (host, share/folder),
// s3 (https://endpoint, bucket/folder), rest (https://server, folder).
type BackupTarget struct {
	ID      string `json:"id,omitempty"`
	Kind    string `json:"kind"`
	Name    string `json:"name,omitempty"`
	Title   string `json:"title,omitempty"` // for people, only in answers
	Address string `json:"address,omitempty"`
	Path    string `json:"path,omitempty"`
	User    string `json:"user,omitempty"`
	Secret  string `json:"secret,omitempty"`  // never in answers
	Machine string `json:"machine,omitempty"` // of a disk
	Disk    string `json:"disk,omitempty"`    // sdb, when it is added
	Erase   bool   `json:"erase,omitempty"`
	HostKey string `json:"host_key,omitempty"` // of an SFTP server
}

// BackupState is what one machine knows about one target.
type BackupState struct {
	At            int64    `json:"at"` // the last complete one
	Tried         int64    `json:"tried"`
	Error         string   `json:"error,omitempty"`
	Verified      int64    `json:"verified"`
	Leads         int64    `json:"leads,omitempty"` // since when checking it is up to this machine
	Sets          []string `json:"sets,omitempty"`
	Channels      string   `json:"channels,omitempty"` // digest of the channel.backup that is there
	ChannelsAt    int64    `json:"channels_at,omitempty"`
	ChannelsTried int64    `json:"channels_tried,omitempty"`
}

type BackupJob struct {
	Phase    string  `json:"phase"` // backup, tidy, verify, restore
	Target   string  `json:"target,omitempty"`
	Set      string  `json:"set,omitempty"`
	Progress float64 `json:"progress"`
	Error    string  `json:"error,omitempty"`
}

type BackupMachine struct {
	ID      string                 `json:"id"`
	Name    string                 `json:"name"`
	Self    bool                   `json:"self"`
	Offline bool                   `json:"offline,omitempty"`
	Sets    []string               `json:"sets"` // what it could back up
	States  map[string]BackupState `json:"states"`
	Job     *BackupJob             `json:"job,omitempty"`
}

type Backup struct {
	Ready    bool            `json:"ready"` // there is a key
	NoFiles  bool            `json:"no_files"`
	Skip     []string        `json:"skip"`
	Targets  []BackupTarget  `json:"targets"`
	Machines []BackupMachine `json:"machines"`
}

type BackupRequest struct {
	Target  BackupTarget `json:"target"`
	Key     string       `json:"key,omitempty"` // of a backup that exists
	NoFiles bool         `json:"no_files,omitempty"`
	Skip    []string     `json:"skip,omitempty"`
	Set     string       `json:"set,omitempty"`
	Round   string       `json:"round,omitempty"`
}

type BackupReply struct {
	Key       string        `json:"key,omitempty"` // to write down
	Found     bool          `json:"found,omitempty"`
	PublicKey string        `json:"public_key,omitempty"`
	Target    *BackupTarget `json:"target,omitempty"`
	Rounds    []BackupRound `json:"rounds,omitempty"`
}

// BackupRound is one backup: the sets in it and their size.
type BackupRound struct {
	ID   string            `json:"id"`
	At   int64             `json:"at"`
	Sets map[string]uint64 `json:"sets"`
}

// Machine is what one machine uses right now. Shares are 0..1 of all of it.
type Machine struct {
	Name        string    `json:"name"`
	Self        bool      `json:"self"`
	Cores       int       `json:"cores"`
	CPU         float64   `json:"cpu"`
	CPUHistory  []float64 `json:"cpu_history"` // the last five minutes, a value every five seconds
	MemHistory  []float64 `json:"mem_history"`
	MemTotal    uint64    `json:"mem_total"`
	MemUsed     uint64    `json:"mem_used"`
	DiskTotal   uint64    `json:"disk_total"`
	DiskFree    uint64    `json:"disk_free"`
	NetIn       float64   `json:"net_in"` // bytes per second
	NetOut      float64   `json:"net_out"`
	Temperature float64   `json:"temperature,omitempty"` // of the processor, if there is a sensor
	Items       []Usage   `json:"items"`
}

// Usage is the part of one app or of a service of the node.
type Usage struct {
	ID   string  `json:"id"`
	Kind string  `json:"kind"` // app or service
	CPU  float64 `json:"cpu"`
	Mem  uint64  `json:"mem"`
	Disk uint64  `json:"disk,omitempty"` // measured now and then
}

// AppTLS is the certificate an app shows.
type AppTLS struct {
	Own   bool  `json:"own"`  // made by the node; phones refuse it
	Fits  bool  `json:"fits"` // it is for the name of the app
	Until int64 `json:"until"`
}

// AppPlace is one machine of the cluster and what the app does there.
type AppPlace struct {
	ID        string   `json:"id"`
	Machine   string   `json:"machine"`
	Online    bool     `json:"online"`
	Chosen    bool     `json:"chosen"`
	Installed bool     `json:"installed"`
	Running   bool     `json:"running"`
	Failing   bool     `json:"failing,omitempty"`
	Blocked   string   `json:"blocked,omitempty"`
	Login     string   `json:"login,omitempty"`
	Found     []Device `json:"found,omitempty"`
	Job       *AppJob  `json:"job,omitempty"`
	Copy      *AppCopy `json:"copy,omitempty"`
}

// AppCopy is the copy of an app's data on a machine where it does not run.
type AppCopy struct {
	At       int64   `json:"at,omitempty"` // when it was last complete and up to date
	Progress float64 `json:"progress"`     // of the first, long copy; -1: none is under way
	Error    string  `json:"error,omitempty"`
}

type AppPort struct {
	Port   int      `json:"port"`
	Name   string   `json:"name"`
	Access []string `json:"access"` // lan, tailnet, tor
}

// AppSecret is something the user has to give the app before it can run.
type AppSecret struct {
	Name     string `json:"name"`
	Optional bool   `json:"optional"`
	Set      bool   `json:"set"`
}

// AppJob is what is happening to an app; with an Error it is what failed.
type AppJob struct {
	Action   string  `json:"action"`
	Phase    string  `json:"phase"`    // prepare, download, start, stop, restart, remove
	Progress float64 `json:"progress"` // 0..1, or -1 when it cannot be measured
	Error    string  `json:"error,omitempty"`
}

type AppRequest struct {
	Secrets map[string]string `json:"secrets,omitempty"`
	Mode    string            `json:"mode,omitempty"`    // in a cluster: follow or on
	On      []string          `json:"on,omitempty"`      // the machines (their id), with mode on
	Fresh   bool              `json:"fresh,omitempty"`   // place: leave the data behind, its machine is gone
	Reach   string            `json:"reach,omitempty"`   // reach: lan or tailnet
	Host    string            `json:"host,omitempty"`    // name: the host name
	Allow   string            `json:"allow,omitempty"`   // allow: addresses in the LAN, "" for none
	Devices string            `json:"devices,omitempty"` // devices: any, nvidia, amd or intel, and serial; "" for none
	Gate    string            `json:"gate,omitempty"`    // gate: off, session or ask
	Cert    string            `json:"cert,omitempty"`    // cert: fullchain.pem
	Key     string            `json:"key,omitempty"`     // cert: privkey.pem
}

// Package is an app of somebody else, as a tar file (see docs/apps.md).
type Package struct {
	Data []byte `json:"data"`
}

// Store is a list of apps of somebody else.
type Store struct {
	ID    string   `json:"id"`
	Name  string   `json:"name"`
	URL   string   `json:"url"`
	Key   string   `json:"key"`
	Apps  []string `json:"apps"` // their names
	At    int64    `json:"at,omitempty"`
	Error string   `json:"error,omitempty"`
}

type StoreRequest struct {
	URL string `json:"url,omitempty"`
	ID  string `json:"id,omitempty"`
	App string `json:"app,omitempty"` // between machines only
}

// PackageInfo is what the node understood of it.
type PackageInfo struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Version string   `json:"version"`
	Sum     string   `json:"sum"`
	Needs   []string `json:"needs"`
}

// Vip sets or clears the virtual IP that the LAN should use.
type Vip struct {
	Address string `json:"address"`
}

// Hello is all that a stranger on the network may see.
type Hello struct {
	Product    string `json:"product"`
	Configured bool   `json:"configured"`
	Paired     bool   `json:"paired"`
	Password   bool   `json:"password,omitempty"` // ways to sign in besides the code
	TOTP       bool   `json:"totp,omitempty"`
	Signer     bool   `json:"signer,omitempty"`
}

// Credentials are what somebody types to sign in or to confirm.
type Credentials struct {
	Password string `json:"password"`
	Code     string `json:"code"`
}

// SignIn is what the settings show about the ways into the node.
type SignIn struct {
	Password  bool      `json:"password"`
	TOTP      bool      `json:"totp"`
	Recovery  int       `json:"recovery"` // codes left for the day the phone is lost
	Signers   []Signer  `json:"signers"`
	Relays    []string  `json:"relays"`
	Terminal  bool      `json:"terminal"`
	Confirmed bool      `json:"confirmed"`
	Sessions  []Session `json:"sessions"`
}

type Signer struct {
	Name string `json:"name"`
	Npub string `json:"npub"`
}

type Session struct {
	ID      string `json:"id"`
	Device  string `json:"device"`
	App     string `json:"app,omitempty"` // good for this app only
	Created int64  `json:"created"`
	Current bool   `json:"current,omitempty"`
}

type TOTP struct {
	Secret string `json:"secret"`
	URI    string `json:"uri"`
	QR     string `json:"qr"` // an image as a data URL
}

// SignerPairing is what a signer app scans. ID asks how it went.
type SignerPairing struct {
	ID  string `json:"id"`
	URI string `json:"uri,omitempty"`
	QR  string `json:"qr,omitempty"`
}

// Terminal is what the page of the terminal shows; Hosts and Gate can be changed.
type Terminal struct {
	On       bool              `json:"on"`
	Allowed  bool              `json:"allowed"` // confirmed a moment ago
	Machines []TerminalMachine `json:"machines"`
	Hosts    []TerminalHost    `json:"hosts"`
	Gate     GateClient        `json:"gate"`
	Key      string            `json:"key,omitempty"` // the public ssh key of this machine
}

type TerminalMachine struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Online bool   `json:"online"`
}

// TerminalHost is a machine outside the cluster, reached over ssh.
type TerminalHost struct {
	Name   string `json:"name"`
	Target string `json:"target"`         // user@host[:port]
	Gate   bool   `json:"gate,omitempty"` // with a certificate from the Kinko Gate
}

// GateClient is the configuration of "kinko-gate ssh".
type GateClient struct {
	URL  string `json:"url"`
	Npub string `json:"npub"`
}

// SignInChange is one change of the settings of the sign-in.
type SignInChange struct {
	Password *string `json:"password,omitempty"` // "" removes it
	Code     string  `json:"code,omitempty"`     // turns the authenticator app on
	Name     string  `json:"name,omitempty"`     // of a signer app
	Npub     string  `json:"npub,omitempty"`     // the signer app to remove
	Relays   *string `json:"relays,omitempty"`
	Terminal *bool   `json:"terminal,omitempty"`
}

// Pairing is the code a browser trades for a session.
type Pairing struct {
	Code    string `json:"code"`
	Expires int64  `json:"expires"` // unix seconds
}

// Use changes one choice after the setup.
type Use struct {
	What  string `json:"what"` // bitcoin, lightning, electrum, alias, external-ip or lnd-rest
	Value string `json:"value"`
}

// Updates is what there is to know about new versions of Raitaro itself.
type Updates struct {
	Version  string            `json:"version"` // of this machine
	Latest   string            `json:"latest,omitempty"`
	Time     int64             `json:"time,omitempty"`
	Size     int64             `json:"size,omitempty"`
	Notes    map[string]string `json:"notes,omitempty"`
	Newer    bool              `json:"newer"` // than what one of the machines runs
	Checked  int64             `json:"checked,omitempty"`
	Error    string            `json:"error,omitempty"`
	Check    bool              `json:"check"` // once a day
	Count    bool              `json:"count"` // and say which version asks
	Source   string            `json:"source"`
	Rolling  string            `json:"rolling,omitempty"` // the version that is being installed
	Stopped  bool              `json:"stopped,omitempty"`
	Machines []UpdateMachine   `json:"machines"`
}

type UpdateMachine struct {
	Name     string  `json:"name"`
	Role     string  `json:"role,omitempty"`
	Self     bool    `json:"self,omitempty"`
	Active   bool    `json:"active,omitempty"`
	Online   bool    `json:"online"`
	Version  string  `json:"version,omitempty"`
	State    string  `json:"state,omitempty"` // load, ready, install, check, done, failed
	Progress float64 `json:"progress"`        // of load, -1 when nobody knows
	Error    string  `json:"error,omitempty"`
}

type UpdateAction struct {
	Version string  `json:"version,omitempty"` // install: the one that was shown
	Check   *bool   `json:"check,omitempty"`   // settings
	Count   *bool   `json:"count,omitempty"`
	Source  *string `json:"source,omitempty"`
}

// UpdateRequest points at the directory with the artifacts of one release.
type UpdateRequest struct {
	Path string `json:"path"`
}

// Used is what a change leaves behind: the new setup and the limits that
// belong to it, shown at the moment of the change.
type Used struct {
	Setup    Setup    `json:"setup"`
	Warnings []string `json:"warnings,omitempty"`
}

type Seed struct {
	Words []string `json:"words"`
	Ask   []int    `json:"ask"` // word numbers (from 1) to repeat
}

// WalletImport points at the folder of an lnd that ran with bbolt: its
// lnddir with data/, tls.cert, tls.key and .wallet-password. OldIsOff is the
// operator's word that this lnd is stopped for good and never starts again.
type WalletImport struct {
	Dir      string `json:"dir"`
	OldIsOff bool   `json:"old_is_off"`
}

type WalletImported struct {
	Pubkey string `json:"pubkey"`
}

// WalletRestore brings a wallet back from its 24 words and, when there were
// channels, the last channel.backup (the static channel backup).
type WalletRestore struct {
	Words  []string `json:"words"`
	Backup []byte   `json:"backup,omitempty"`
}

type SeedConfirm struct {
	Words []string `json:"words"` // the asked words, in order of Ask
}

type SSHKey struct {
	Key string `json:"key"`
}

type Power struct {
	Action string `json:"action"` // reboot or poweroff
}

type Error struct {
	Error string `json:"error"`
}
