// End-to-end: @getalby/sdk (a third-party NWC client) against raitaro-nwc on regtest lnd.
// SDK_DIR: a folder whose node_modules has @getalby/sdk and ws.
import { createRequire } from 'node:module';
import { readFileSync } from 'node:fs';
import { execFileSync } from 'node:child_process';
const require = createRequire((process.env.SDK_DIR ?? process.cwd()) + '/package.json');
globalThis.WebSocket ??= require('ws');
const { NWCClient } = require('@getalby/sdk/nwc');
const lncliB = (...a) => JSON.parse(execFileSync('podman', ['exec', 'nwc-lndb', 'lncli', '--network=regtest', ...a]).toString());
const lncliA = (...a) => JSON.parse(execFileSync('podman', ['exec', 'nwc-lnda', 'lncli', '--network=regtest', ...a]).toString());
const cln = process.env.LIGHTNING === 'cln';
const clnA = (...a) => JSON.parse(execFileSync('podman', ['exec', 'nwc-lnda', 'lightning-cli', '--lightning-dir=/cln', '--network=regtest', '-k', ...a]).toString());
const invoiceA = (sats, memo) => { if (!cln) return lncliA('addinvoice', '--amt', String(sats), '--memo', memo); const i = clnA('invoice', `amount_msat=${sats * 1000}`, `label=${memo}`, `description=${memo}`); return { payment_request: i.bolt11, r_hash: i.payment_hash }; };
const stateA = (hash) => cln ? (clnA('listinvoices', `payment_hash=${hash}`).invoices[0].status === 'paid' ? 'SETTLED' : 'OPEN') : lncliA('lookupinvoice', hash).state;
const invoiceB = (sats, memo = 'shop') => lncliB('addinvoice', '--amt', String(sats), '--memo', memo);
const cli = (...a) => execFileSync('../raitaro-nwc', [...a, '--config', 'config.json']).toString();
const link = (out) => out.match(/nostr\+walletconnect:\S+/)[0];
const appUri = link(cli('new', 'App', '--budget', '5000', '--max-payment', '2000'));
const app = new NWCClient({ nostrWalletConnectUrl: appUri });
const kasse = new NWCClient({ nostrWalletConnectUrl: link(cli('new', 'Kasse', '--receive-only')) });
const probe = new NWCClient({ nostrWalletConnectUrl: readFileSync('probe.txt', 'utf8').match(/nostr\+walletconnect:\S+/)[0] });
let fails = 0;
const ok = (name, cond, extra = '') => { console.log(`${cond ? 'PASS' : 'FAIL'}  ${name} ${extra}`); if (!cond) fails++; };
const code = async (p) => { try { await p; return 'no error'; } catch (e) { return e.code ?? e.message; } };
const timed = (p, ms = 8000) => Promise.race([p, new Promise((_, rej) => setTimeout(() => rej({ code: 'CLIENT_TIMEOUT' }), ms))]);

const info = await app.getInfo();
ok('get_info', info.alias === 'Test node' && info.methods.includes('pay_invoice') && info.network === 'regtest', JSON.stringify({ alias: info.alias, network: info.network }));
const bal = await app.getBalance();
ok('get_balance capped at budget', bal.balance === 5_000_000, `${bal.balance} msat`);
const b0 = await app.getBudget();
ok('get_budget', b0.total_budget === 5_000_000 && b0.used_budget === 0 && b0.renewal_period === 'daily', JSON.stringify(b0));

const inv1 = invoiceB(1000, 'Kaffee');
const pay1 = await app.payInvoice({ invoice: inv1.payment_request });
const settled = lncliB('lookupinvoice', inv1.r_hash);
ok('pay_invoice 1000 sats', pay1.preimage?.length === 64 && settled.state === 'SETTLED', `preimage ${pay1.preimage?.slice(0, 12)}… B: ${settled.state}`);
const again = await app.payInvoice({ invoice: inv1.payment_request });
ok('same invoice again = same preimage, no second payment', again.preimage === pay1.preimage);

ok('max-payment 2000: 3000 refused', (await code(app.payInvoice({ invoice: invoiceB(3000).payment_request }))) === 'QUOTA_EXCEEDED');
await app.payInvoice({ invoice: invoiceB(1500).payment_request });
await app.payInvoice({ invoice: invoiceB(1500).payment_request });
const b1 = await app.getBudget();
ok('budget used 4000', b1.used_budget === 4_000_000, `${b1.used_budget}`);
ok('over the daily budget refused', (await code(app.payInvoice({ invoice: invoiceB(1500).payment_request }))) === 'QUOTA_EXCEEDED');

const zero = lncliB('addinvoice');
const pz = await app.payInvoice({ invoice: zero.payment_request, amount: 300_000 });
ok('zero-amount invoice with amount', pz.preimage && lncliB('lookupinvoice', zero.r_hash).amt_paid_sat === '300');

// Self-payment: an invoice this node itself made (the hub's own Lightning
// address, zapped by the hub's own wallets). LND routes the payment out
// over a channel and back in; without allow_self_payment it is refused.
const self = invoiceA(21, 'self zap');
const ps = await app.payInvoice({ invoice: self.payment_request });
const selfSettled = { state: stateA(self.r_hash) };
ok('self-payment (own invoice)', ps.preimage?.length === 64 && selfSettled.state === 'SETTLED', `A: ${selfSettled.state}`);

const cancel = invoiceB(200, 'wird storniert');
execFileSync('podman', ['exec', 'nwc-lndb', 'lncli', '--network=regtest', 'cancelinvoice', cancel.r_hash]);
const before = (await app.getBudget()).used_budget;
ok('failed payment -> PAYMENT_FAILED', (await code(app.payInvoice({ invoice: cancel.payment_request }))) === 'PAYMENT_FAILED');
ok('failed payment costs no budget', (await app.getBudget()).used_budget === before);

ok('receive-only may not pay', (await code(kasse.payInvoice({ invoice: invoiceB(10).payment_request }))) === 'RESTRICTED');
const mk = await kasse.makeInvoice({ amount: 21_000, description: 'Spende' });
ok('make_invoice', mk.invoice?.startsWith('lnbcrt210n') && mk.state === 'pending', mk.invoice?.slice(0, 16));
lncliB('payinvoice', '--force', '--json', mk.invoice);
const lk = await kasse.lookupInvoice({ payment_hash: mk.payment_hash });
ok('lookup_invoice settled', lk.state === 'settled' && lk.preimage?.length === 64, lk.state);
ok('other connection cannot see it', (await code(app.lookupInvoice({ payment_hash: mk.payment_hash }))) === 'NOT_FOUND');
const lt = await app.listTransactions({ limit: 10 });
ok('list_transactions: only own, settled', lt.transactions.length === 5 && lt.transactions.every((t) => t.type === 'outgoing'), `${lt.transactions.length} of total ${lt.total_count}`);
const node = { state: stateA(mk.payment_hash) };
ok('invoice is on our node', node.state === 'SETTLED');

let rev; try { await timed(probe.getInfo()); rev = 'answered'; } catch (e) { rev = JSON.stringify(e.relayErrors ?? e.code); }
ok('revoked link refused by the relay', rev.includes('not a connection of this wallet'), rev);

// NIP-04 (old clients): hand-made request with nostr-tools.
const { finalizeEvent, getPublicKey } = require('nostr-tools/pure');
const nip04 = require('nostr-tools/nip04');
const u = new URL(appUri.replace('nostr+walletconnect://', 'http://'));
const wallet = u.hostname, secret = Uint8Array.from(Buffer.from(u.searchParams.get('secret'), 'hex'));
const ws = new (require('ws'))('ws://127.0.0.1:17447');
await new Promise((r) => ws.on('open', r));
const content = await nip04.encrypt(secret, wallet, JSON.stringify({ method: 'get_balance', params: {} }));
const req = finalizeEvent({ kind: 23194, created_at: Math.floor(Date.now() / 1000), tags: [['p', wallet]], content }, secret);
const answer = new Promise((r) => ws.on('message', async (m) => { const msg = JSON.parse(m); if (msg[0] === 'EVENT' && msg[2].kind === 23195) r(msg[2]); }));
ws.send(JSON.stringify(['REQ', 's', { kinds: [23195], authors: [wallet], '#e': [req.id] }]));
ws.send(JSON.stringify(['EVENT', req]));
const ev = await answer;
const reply = JSON.parse(await nip04.decrypt(secret, wallet, ev.content));
const b2 = await app.getBudget();
ok('NIP-04 request answered in NIP-04', ev.content.includes('?iv=') && reply.result?.balance === b2.total_budget - b2.used_budget, JSON.stringify(reply.result));
ws.close();
app.close(); kasse.close(); probe.close();
await new Promise((r) => setTimeout(r, 200));
console.log(fails ? `\n${fails} FAILED` : '\nall passed');
process.exit(fails ? 1 : 0);
