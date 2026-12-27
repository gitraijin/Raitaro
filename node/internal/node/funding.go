package node

// A channel that a wallet elsewhere pays for: a hardware wallet, through the program
// it is used with. lnd names an address, the other wallet signs a payment to it
// without sending it, and lnd sends it once the peer has signed the way back. Sent
// earlier, the money would be stuck: hence only signed PSBTs, and nothing in between.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"

	"raitaro/internal/api"
)

// fundingTime: peers forget a channel that is not paid for after ten minutes.
const fundingTime = 9*time.Minute + 30*time.Second

var (
	errNoFunding = errors.New("this channel is not waiting any more; do not send the payment, start again")
	errNoPSBT    = errors.New("that is not a PSBT")
	errUnsigned  = errors.New("the PSBT is not signed yet")
	errReserve   = errors.New("the node first needs a small reserve of its own on-chain: 10000 sat for each channel, 100000 at most")
)

type funding struct {
	api.Funding
	key    string // the id as lnd wants it
	given  string // the transaction lnd has taken; it stays this one
	busy   bool   // it is being handed over
	events chan fundEvent
	stop   context.CancelFunc
}

type fundEvent struct {
	Fund *struct {
		Address string `json:"funding_address"`
		Amount  sats   `json:"funding_amount"`
	} `json:"psbt_fund"`
	Pending *struct {
		TxID []byte
	} `json:"chan_pending"`
	err error
}

// waiting is what the window shows of it.
func (n *Node) waitingFunding() *api.Funding {
	n.fundMu.Lock()
	defer n.fundMu.Unlock()
	if n.funding == nil || time.Now().Unix() >= n.funding.Until {
		return nil
	}
	f := n.funding.Funding
	return &f
}

func (n *Node) fund(l lnd, in api.LightningRequest) (*api.Funding, error) {
	pubkey, host, err := peerOf(in.Peer)
	if err != nil {
		return nil, err
	}
	if in.Amount < 20000 {
		return nil, errors.New("a channel needs at least 20000 sat")
	}
	if in.Address != "" && !addressForm.MatchString(in.Address) {
		return nil, errors.New("that is not an address")
	}
	if err := n.dropFunding(l, ""); err != nil {
		return nil, err
	}
	if err := l.reserve(in.Private); err != nil {
		return nil, err
	}
	if err := l.connect(pubkey, host); err != nil {
		return nil, err
	}
	id := make([]byte, 32)
	if _, err := rand.Read(id); err != nil {
		return nil, err
	}
	// The stream has to outlive this request: it tells how it ends.
	ctx, stop := context.WithCancel(context.Background())
	f := &funding{key: base64.StdEncoding.EncodeToString(id), events: make(chan fundEvent, 4), stop: stop,
		Funding: api.Funding{ID: hex.EncodeToString(id), Peer: pubkey, Alias: aliasOf(l.alias(pubkey), pubkey), PayTo: in.Address, Until: time.Now().Add(fundingTime).Unix()}}
	key, _ := hex.DecodeString(pubkey)
	req := map[string]any{"node_pubkey": base64.StdEncoding.EncodeToString(key), "local_funding_amount": strconv.FormatInt(in.Amount, 10), "private": in.Private,
		"funding_shim": map[string]any{"psbt_shim": map[string]any{"pending_chan_id": f.key}}}
	if in.Address != "" {
		req["close_address"] = in.Address
	}
	go lnd{ctx: ctx, macaroon: l.macaroon}.follow(req, f.events)
	select {
	case e := <-f.events:
		if e.err == nil && (e.Fund == nil || int64(e.Fund.Amount) != in.Amount) {
			e.err = errors.New("lnd: it did not name an address")
		}
		if e.err != nil {
			l.forget(f)
			return nil, noPayout(e.err)
		}
		f.Address, f.Amount = e.Fund.Address, int64(e.Fund.Amount)
	case <-time.After(60 * time.Second):
		l.forget(f)
		return nil, errors.New("the peer does not answer")
	}
	n.fundMu.Lock()
	defer n.fundMu.Unlock()
	if n.funding != nil { // two pages at once
		l.forget(f)
		return nil, errors.New("another channel is waiting for its payment")
	}
	n.funding = f
	time.AfterFunc(time.Until(time.Unix(f.Until, 0)), func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		n.dropFunding(lnd{ctx: ctx, macaroon: l.macaroon}, f.ID)
	})
	shown := f.Funding
	return &shown, nil
}

// reserve: lnd keeps something back to raise the fee of a forced closing, and opens
// no channel without it. Better said now than after somebody has signed.
func (l lnd) reserve(private bool) error {
	more := 1
	if private { // lnd does not count these
		more = 0
	}
	var need struct {
		Sat sats `json:"required_reserve"`
	}
	var have struct {
		Total sats `json:"total_balance"`
	}
	if l.call("GET", fmt.Sprintf("/v2/wallet/reserve?additional_public_channels=%d", more), nil, &need) != nil || l.call("GET", "/v1/balance/blockchain", nil, &have) != nil {
		return nil // lnd says it itself later
	}
	if have.Total < need.Sat {
		return errReserve
	}
	return nil
}

func noPayout(err error) error {
	if err != nil && strings.Contains(err.Error(), "shutdown") {
		return errors.New("this peer does not accept a fixed address for the payout")
	}
	return err
}

// follow opens a channel and passes on what lnd tells about it.
func (l lnd) follow(req any, events chan<- fundEvent) {
	res, err := lndDo(l.ctx, "POST", "/v1/channels/stream", l.macaroon, req, 0)
	if err != nil {
		events <- fundEvent{err: err}
		return
	}
	defer res.Body.Close()
	for r := bufio.NewReaderSize(res.Body, 1<<16); ; {
		line, err := r.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) == 0 {
			events <- fundEvent{err: errUnsure}
			return
		}
		var e fundEvent
		if e.err = streamed(line, res.Status, &e); e.err != nil || e.Pending != nil || err != nil {
			events <- e
			return
		}
		if e.Fund != nil {
			events <- e
		}
	}
}

// forget tells lnd that nobody pays.
func (l lnd) forget(f *funding) {
	l.call("POST", "/v1/funding/step", map[string]any{"shim_cancel": map[string]string{"pending_chan_id": f.key}}, nil)
	f.stop()
}

// dropFunding gives up the channel that waits: the one with this id, or any.
func (n *Node) dropFunding(l lnd, id string) error {
	n.fundMu.Lock()
	f := n.funding
	if f == nil || id != "" && f.ID != id {
		n.fundMu.Unlock()
		return nil
	}
	if f.busy {
		n.fundMu.Unlock()
		return errors.New("another channel is waiting for its payment")
	}
	n.funding = nil
	n.fundMu.Unlock()
	l.forget(f)
	return nil
}

// funded takes the signed payment. lnd looks at it, lets the peer sign and sends it.
func (n *Node) funded(l lnd, in api.LightningRequest) (any, error) {
	raw, txid, err := readPSBT(in.PSBT)
	if err != nil {
		return nil, err
	}
	n.fundMu.Lock()
	f := n.funding
	if f == nil || f.ID != in.Hash || time.Now().Unix() >= f.Until {
		n.fundMu.Unlock()
		return nil, errNoFunding
	}
	if f.busy {
		n.fundMu.Unlock()
		return nil, errors.New("another channel is waiting for its payment")
	}
	f.busy = true
	given := f.given
	n.fundMu.Unlock()
	done := func(over bool) {
		n.fundMu.Lock()
		defer n.fundMu.Unlock()
		f.busy, f.given = false, given
		if over && n.funding == f {
			n.funding = nil
		}
	}
	step := func(name, field string) error {
		return l.call("POST", "/v1/funding/step", map[string]any{name: map[string]string{field: base64.StdEncoding.EncodeToString(raw), "pending_chan_id": f.key}}, nil)
	}
	if given == "" {
		if err := step("psbt_verify", "funded_psbt"); err != nil {
			done(false)
			return nil, wrongPSBT(err)
		}
		given = txid
	} else if given != txid {
		done(false)
		return nil, errors.New("this is another payment than the one before; give up this channel and start again")
	}
	if err := step("psbt_finalize", "signed_psbt"); err != nil {
		if !strings.HasPrefix(err.Error(), "lnd: ") { // no answer: it may be on its way
			done(true)
			return nil, errUnsure
		}
		done(false)
		return nil, wrongPSBT(err)
	}
	select {
	case e := <-f.events:
		done(true)
		f.stop()
		if e.err != nil {
			log.Printf("lightning: the channel was not opened: %v", e.err)
			return nil, e.err
		}
		id := slices.Clone(e.Pending.TxID)
		slices.Reverse(id)
		return map[string]string{"txid": hex.EncodeToString(id)}, nil
	case <-l.ctx.Done():
		done(true)
		return nil, errUnsure
	}
}

func wrongPSBT(err error) error {
	switch text := strings.ToLower(err.Error()); {
	case strings.Contains(text, "reserved wallet balance"):
		return errReserve
	case strings.Contains(text, "output"):
		return errors.New("this payment does not send the exact amount to the address of the channel")
	case strings.Contains(text, "segwit"):
		return errors.New("the payment must come from SegWit addresses only (bc1…)")
	}
	return err
}

// readPSBT takes a PSBT as base64 or hex and looks whether every input has a signature.
// The newer format (BIP 370, what Bitcoin Core writes) becomes the one lnd reads.
func readPSBT(text string) (raw []byte, txid string, err error) {
	text = strings.Join(strings.Fields(text), "")
	if strings.HasPrefix(strings.ToLower(text), "70736274ff") {
		raw, err = hex.DecodeString(text)
	} else {
		raw, err = base64.StdEncoding.DecodeString(text)
	}
	if err != nil || !bytes.HasPrefix(raw, []byte("psbt\xff")) {
		return nil, "", errNoPSBT
	}
	r := &psbtReader{rest: raw[5:]}
	global := r.fields()
	tx, inputs, outputs := global.get(0x00), uint64(0), uint64(0)
	newer := tx == nil && bytes.Equal(global.get(0xfb), []byte{2, 0, 0, 0})
	if newer {
		inputs, outputs = (&psbtReader{rest: global.get(0x04)}).number(), (&psbtReader{rest: global.get(0x05)}).number()
	} else {
		t := &psbtReader{rest: tx}
		t.take(4)
		inputs = t.number()
		if t.bad {
			return nil, "", errNoPSBT
		}
	}
	if r.bad || inputs == 0 || inputs > 1000 || outputs > 1000 {
		return nil, "", errNoPSBT
	}
	ins, outs := make([]psbtMap, inputs), make([]psbtMap, outputs)
	for i := range ins {
		ins[i] = r.fields()
	}
	for i := range outs {
		outs[i] = r.fields()
	}
	if r.bad {
		return nil, "", errNoPSBT
	}
	for _, in := range ins {
		if !slices.ContainsFunc(in, func(f psbtField) bool {
			// partial, final (two kinds), and the two of Taproot
			return len(f.value) > 0 && slices.Contains([]byte{0x02, 0x07, 0x08, 0x13, 0x14}, f.key[0])
		}) {
			return nil, "", errUnsigned
		}
	}
	if newer {
		if tx = unsignedTx(global, ins, outs); tx == nil {
			return nil, "", errNoPSBT
		}
		raw = append([]byte("psbt\xff"), append(psbtMap{{[]byte{0}, tx}}, global...).append(nil, 0x02, 0x03, 0x04, 0x05, 0x06, 0xfb)...)
		for _, in := range ins {
			raw = in.append(raw, 0x0e, 0x0f, 0x10, 0x11, 0x12)
		}
		for _, out := range outs {
			raw = out.append(raw, 0x03, 0x04)
		}
	}
	once := sha256.Sum256(tx)
	id := sha256.Sum256(once[:])
	slices.Reverse(id[:])
	return raw, hex.EncodeToString(id[:]), nil
}

// unsignedTx puts the transaction together that a newer PSBT has in pieces; nil if one is missing.
func unsignedTx(global psbtMap, ins, outs []psbtMap) []byte {
	four := func(m psbtMap, kind byte, otherwise uint32) uint32 {
		if v := m.get(kind); len(v) == 4 {
			return binary.LittleEndian.Uint32(v)
		}
		return otherwise
	}
	tx := binary.LittleEndian.AppendUint32(nil, four(global, 0x02, 2))
	tx = appendNumber(tx, uint64(len(ins)))
	// The lock time: the highest an input asks for, by height if all of these can.
	var height, date uint32
	byHeight, asked := true, false
	for _, in := range ins {
		prev, at := in.get(0x0e), in.get(0x0f)
		if len(prev) != 32 || len(at) != 4 {
			return nil
		}
		tx = append(append(tx, prev...), at...)
		tx = append(tx, 0) // no script: it is not signed
		tx = binary.LittleEndian.AppendUint32(tx, four(in, 0x10, 0xffffffff))
		d, h := four(in, 0x11, 0), four(in, 0x12, 0)
		asked = asked || d > 0 || h > 0
		byHeight = byHeight && (h > 0 || d == 0)
		date, height = max(date, d), max(height, h)
	}
	tx = appendNumber(tx, uint64(len(outs)))
	for _, out := range outs {
		amount, script := out.get(0x03), out.get(0x04)
		if len(amount) != 8 || len(script) == 0 {
			return nil
		}
		tx = append(appendNumber(append(tx, amount...), uint64(len(script))), script...)
	}
	lock := four(global, 0x03, 0)
	if asked && byHeight {
		lock = height
	} else if asked {
		lock = date
	}
	return binary.LittleEndian.AppendUint32(tx, lock)
}

type psbtField struct{ key, value []byte }

type psbtMap []psbtField

// get is the value of a kind that comes once and has no more to its key.
func (m psbtMap) get(kind byte) []byte {
	for _, f := range m {
		if len(f.key) == 1 && f.key[0] == kind {
			return f.value
		}
	}
	return nil
}

// append writes the map without these kinds, and its end.
func (m psbtMap) append(to []byte, without ...byte) []byte {
	for _, f := range m {
		if !slices.Contains(without, f.key[0]) {
			to = append(appendNumber(to, uint64(len(f.key))), f.key...)
			to = append(appendNumber(to, uint64(len(f.value))), f.value...)
		}
	}
	return append(to, 0)
}

func appendNumber(to []byte, n uint64) []byte {
	switch {
	case n < 0xfd:
		return append(to, byte(n))
	case n <= 0xffff:
		return binary.LittleEndian.AppendUint16(append(to, 0xfd), uint16(n))
	case n <= 0xffffffff:
		return binary.LittleEndian.AppendUint32(append(to, 0xfe), uint32(n))
	}
	return binary.LittleEndian.AppendUint64(append(to, 0xff), n)
}

type psbtReader struct {
	rest []byte
	bad  bool
}

func (r *psbtReader) take(n uint64) []byte {
	if r.bad || n > uint64(len(r.rest)) {
		r.bad = true
		return nil
	}
	out := r.rest[:n:n]
	r.rest = r.rest[n:]
	return out
}

func (r *psbtReader) number() uint64 {
	b := r.take(1)
	if r.bad {
		return 0
	}
	size := map[byte]uint64{0xfd: 2, 0xfe: 4, 0xff: 8}[b[0]]
	if size == 0 {
		return uint64(b[0])
	}
	wide := make([]byte, 8)
	copy(wide, r.take(size))
	return binary.LittleEndian.Uint64(wide)
}

// fields reads one map up to its end.
func (r *psbtReader) fields() (out psbtMap) {
	for {
		n := r.number()
		if r.bad || n == 0 {
			return out
		}
		key := r.take(n)
		value := r.take(r.number())
		if r.bad {
			return nil
		}
		out = append(out, psbtField{key, value})
	}
}

// streamed reads one line of an answer that comes bit by bit.
func streamed(line []byte, status string, out any) error {
	var x struct {
		Result  json.RawMessage
		Error   *struct{ Message string }
		Message string
	}
	if err := json.Unmarshal(line, &x); err != nil {
		return err
	}
	if x.Error != nil || len(x.Result) == 0 {
		text := x.Message
		if x.Error != nil {
			text = x.Error.Message
		}
		return fmt.Errorf("lnd: %s", cmpOr(text, status))
	}
	return json.Unmarshal(x.Result, out)
}
