# The backup of "raitaro app dump btcpay": run with sh inside the postgres
# container, prints SQL. The databases can be restored one by one with psql.
set -e
if [ -z "${RAITARO_DATABASES:-}" ]; then # a Postgres of its own
  exec pg_dumpall -U btcpay
fi
for db in $RAITARO_DATABASES; do
  pg_dump --create --no-owner --no-acl "$db"
done
