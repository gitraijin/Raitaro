# Metrics for raitarod (node/internal/node/metrics.go): run with sh inside the
# postgres container, prints samples named raitaro_btcpay_*.
if [ -n "${RAITARO_DATABASES:-}" ]; then
  db=${RAITARO_DATABASES%% *}
else # a Postgres of its own
  db=$(psql -U btcpay -d btcpay -Atc "select datname from pg_database where datname like 'btcpayserver%' order by 1 limit 1")
fi
[ -n "$db" ] || exit 0
psql -U btcpay -d "$db" -At <<'SQL'
select 'raitaro_btcpay_invoices ' || count(*) from "Invoices";
select 'raitaro_btcpay_payjoin_payments ' || count(*) from "Payments" where "Blob2"::text ilike '%payjoin%';
SQL
