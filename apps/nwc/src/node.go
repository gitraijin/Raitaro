package main

import "context"

// Node is what the service needs from the Lightning node: lnd (lnd.go) or Core
// Lightning (cln.go). The types are lnd's, it was here first.
//
// pay and track say SUCCEEDED or FAILED only when that is final. A nodeError from
// pay means that nothing was paid and nothing is on its way; one with status 404
// from track, that the node never sent it. Every other error leaves it open.
type Node interface {
	info(ctx context.Context) (Info, error)
	balanceMsat(ctx context.Context) (int64, error)
	decode(ctx context.Context, invoice string) (PayReq, error)
	pay(ctx context.Context, invoice string, amountMsat, feeLimitMsat int64, timeout int) (Payment, error)
	track(ctx context.Context, hash string) (Payment, error)
	addInvoice(ctx context.Context, amountMsat int64, memo, descHashHex string, expiry int64) (Invoice, string, error)
	lookupInvoice(ctx context.Context, hashHex string) (Invoice, error)
}

func newNode(c *Config) (Node, error) {
	if c.CLNREST != "" {
		return newCLN(c)
	}
	return newLND(c)
}
