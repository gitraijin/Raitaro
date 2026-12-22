package node

// Apps with their data in the node's own Postgres ("database: [a, b]" in the
// app.yml: the names, each followed by the network). In a cluster that database
// is replicated, so such an app loses nothing when another machine takes over.
//
// Its containers reach the database at 127.0.0.1:5433, which raitarod hands to
// the socket: Postgres itself has no port, and in pg_hba (DBAccess) the role of
// the app may open its own databases and no others.
//
// BTCPay used to bring a Postgres of its own. An installation like that goes on
// as it was, on one machine, until "raitaro app migrate" moves its data over.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"raitaro/internal/api"
)

const (
	appDBAddr = "127.0.0.1:5433"
	pgSocket  = "/run/raitaro-pg/.s.PGSQL.5432"
	// movingMark is the comment on a database that a move has not finished.
	movingMark = "raitaro: moving"
	ownDBDir   = "postgres"        // below /data/apps/<id>
	ownDBDone  = "postgres.unused" // next to it: that one is not used any more
)

// appHBA is the line of pg_hba.conf for BTCPay, the one app with a database.
// image/mkosi.extra/usr/lib/raitaro/postgres has the same one for a single node.
const appHBA = `local "/^(btcpayserver|nbxplorer)[a-z0-9]*$" btcpay scram-sha-256`

var (
	dbNameRe     = regexp.MustCompile(`^[a-z][a-z0-9]{0,40}$`)
	dbPasswordRe = regexp.MustCompile(`^[A-Za-z0-9]{16,128}$`)
)

func imageManifest(id string) []byte {
	data, _ := os.ReadFile(filepath.Join(appsDir, id, "app.yml"))
	return data
}

func hasDatabase(id string) bool {
	return !isPackage(id) && len(manifestList(imageManifest(id), "database")) > 0
}

// ownDatabase: the app still runs on the Postgres it brought along.
func ownDatabase(id string) bool { return hasDatabase(id) && ownDatabaseIn(appData(id)) }

func ownDatabaseIn(dir string) bool {
	if _, err := os.Lstat(filepath.Join(dir, ownDBDone)); err == nil {
		return false
	}
	entries, _ := os.ReadDir(filepath.Join(dir, ownDBDir))
	return len(entries) > 0
}

type appDB struct {
	role, password string
	names          []string
}

func readAppDB(id string) (appDB, error) {
	env := readEnv(filepath.Join(appConfigRoot, id, ".env"))
	d := appDB{role: id, password: env["POSTGRES_PASSWORD"]}
	for _, name := range manifestList(imageManifest(id), "database") {
		d.names = append(d.names, name+env["RAITARO_NETWORK"])
	}
	for _, name := range append([]string{d.role}, d.names...) {
		if !dbNameRe.MatchString(name) || name == "lnd" || name == "postgres" {
			return d, fmt.Errorf("%q cannot be a database of an app", name)
		}
	}
	if !dbPasswordRe.MatchString(d.password) {
		return d, errors.New("the app has no usable database password")
	}
	return d, nil
}

// waitWritable: after a switch the database needs a moment to become primary.
func waitWritable(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	for {
		out, err := psql(ctx, "SELECT pg_is_in_recovery()")
		if err == nil && out == "f" {
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.New("the node's database is not ready")
		case <-time.After(time.Second):
		}
	}
}

// ensureRole gives the app its role with the password this machine knows; the
// machines of a cluster need not agree on one.
func (d appDB) ensureRole(ctx context.Context) error {
	have, err := psql(ctx, "SELECT count(*) FROM pg_roles WHERE rolname='"+d.role+"'")
	if err != nil {
		return err
	}
	verb := "ALTER"
	if have == "0" {
		verb = "CREATE"
	}
	_, err = psql(ctx, fmt.Sprintf("%s ROLE %s LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE CONNECTION LIMIT 90 PASSWORD '%s'", verb, d.role, d.password))
	return err
}

func (d appDB) create(ctx context.Context, name string) error {
	// NBXplorer sorts by bytes and wants the collation C.
	_, err := psql(ctx, fmt.Sprintf("CREATE DATABASE %s OWNER %s TEMPLATE template0 ENCODING 'UTF8' LC_COLLATE 'C' LC_CTYPE 'C'", name, d.role))
	return err
}

// comment returns whether the database is there, and its comment.
func dbComment(ctx context.Context, name string) (there bool, comment string, err error) {
	out, err := psql(ctx, "SELECT 'x' || coalesce(shobj_description(oid, 'pg_database'), '') FROM pg_database WHERE datname='"+name+"'")
	comment, there = strings.CutPrefix(out, "x")
	return there, comment, err
}

// readyAppDB runs before an app starts: its role and databases are there.
func readyAppDB(ctx context.Context, id string) error {
	if !hasDatabase(id) || ownDatabase(id) {
		return nil
	}
	d, err := readAppDB(id)
	if err != nil {
		return err
	}
	if err := waitWritable(ctx); err != nil {
		return err
	}
	if err := d.ensureRole(ctx); err != nil {
		return err
	}
	for _, name := range d.names {
		there, comment, err := dbComment(ctx, name)
		if err != nil {
			return err
		}
		if comment == movingMark {
			return fmt.Errorf("the move of %s was not finished", name)
		}
		if !there {
			if err := d.create(ctx, name); err != nil {
				return err
			}
		}
	}
	return nil
}

// runAppDB hands 127.0.0.1:5433 to the socket of Postgres. A mount of the
// socket would point to nothing after each restart of Postgres.
func runAppDB(ctx context.Context) {
	for ctx.Err() == nil {
		l, err := net.Listen("tcp4", appDBAddr)
		if err != nil {
			log.Printf("database for the apps: %v", err)
		} else {
			stop := context.AfterFunc(ctx, func() { l.Close() })
			forwardTCP(l, "unix", pgSocket)
			stop()
			l.Close()
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}

// migrateApp moves an app from the Postgres it brought along into the one of
// the node. The app stands still meanwhile. The old database is only read, and
// its folder stays; until everything is over and counted, the app can go back.
func (n *Node) migrateApp(ctx context.Context, id string) (err error) {
	if !ownDatabase(id) {
		return errors.New("the app uses the node's database already")
	}
	d, err := readAppDB(id)
	if err != nil {
		return err
	}
	if err := waitWritable(ctx); err != nil {
		return err
	}
	if err := roomFor(filepath.Join(appData(id), ownDBDir)); err != nil {
		return err
	}
	services, err := appCompose(ctx, id, "config", "--services")
	if err != nil {
		return err
	}
	others := slices.DeleteFunc(strings.Fields(services), func(s string) bool { return s == ownDBDir })
	moved := false
	defer func() {
		if err != nil && !moved {
			back, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			if _, e := appCompose(back, id, "up", "-d"); e != nil {
				err = errors.Join(err, fmt.Errorf("starting it again as it was: %w", e))
			}
		}
	}()
	if _, err := appCompose(ctx, id, append([]string{"stop"}, others...)...); err != nil {
		return err
	}
	if _, err := appCompose(ctx, id, "up", "-d", "--wait", ownDBDir); err != nil {
		return err
	}
	if err := d.ensureRole(ctx); err != nil {
		return err
	}
	inside := func(script string, args ...string) (string, error) {
		return appCompose(ctx, id, append([]string{"exec", "-T", ownDBDir, "bash", "-c", script, "move"}, args...)...)
	}
	const older = `old() { "$1" -h 127.0.0.1 -p 5432 -U btcpay "${@:2}"; }; `
	const newer = `new() { PGPASSWORD=$POSTGRES_PASSWORD psql -h 127.0.0.1 -p 5433 -U btcpay -v ON_ERROR_STOP=1 -XqAt "$@"; }; `
	have, err := inside(older + `export PGPASSWORD=$POSTGRES_PASSWORD; old psql -d btcpay -XAtc "select datname from pg_database"`)
	if err != nil {
		return err
	}
	for _, name := range d.names {
		there, comment, err := dbComment(ctx, name)
		if err != nil {
			return err
		}
		if there && comment != movingMark {
			return fmt.Errorf("the node's database has a %s already", name)
		}
		if there { // a move that was cut off
			if _, err := psql(ctx, "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
				return err
			}
		}
		if err := d.create(ctx, name); err != nil {
			return err
		}
		if _, err := psql(ctx, "COMMENT ON DATABASE "+name+" IS '"+movingMark+"'"); err != nil {
			return err
		}
		if !slices.Contains(strings.Fields(have), name) {
			continue // it never got that far
		}
		if _, err := inside("set -euo pipefail; "+older+newer+`export PGPASSWORD=$POSTGRES_PASSWORD
			old pg_dump --no-owner --no-acl "$1" | new -1 -f - -d "$1" >/dev/null; new -d "$1" -c ANALYZE`, name); err != nil {
			return fmt.Errorf("copying %s: %w", name, err)
		}
		out, err := inside("set -euo pipefail; "+older+newer+`export PGPASSWORD=$POSTGRES_PASSWORD
			q="select format('select %L, count(*) from %I.%I;', schemaname || '.' || tablename, schemaname, tablename) from pg_tables
			   where schemaname not in ('pg_catalog', 'information_schema') order by 1 \gexec"
			a=$(echo "$q" | old psql -v ON_ERROR_STOP=1 -XqAt -d "$1"); b=$(echo "$q" | new -d "$1")
			[ "$a" = "$b" ] && echo "same $(echo "$a" | grep -c .)" || { echo "the copy differs from the original" >&2; exit 1; }`, name)
		if err != nil {
			return fmt.Errorf("checking %s: %w", name, err)
		}
		log.Printf("app %s: %s moved, %s tables", id, name, strings.TrimPrefix(strings.TrimSpace(out), "same "))
	}
	for _, name := range d.names {
		if _, err := psql(ctx, "COMMENT ON DATABASE "+name+" IS NULL"); err != nil {
			return err
		}
	}
	if _, err := appCompose(ctx, id, "down"); err != nil {
		return err
	}
	// From here on the new one counts.
	if _, err := WriteFile(filepath.Join(appData(id), ownDBDone), []byte("moved into the node's database "+time.Now().UTC().Format(time.DateOnly)+"\n"), 0o600, 0, 0); err != nil {
		return err
	}
	moved = true
	if err := setupApp(ctx, id, false); err != nil {
		return err
	}
	if c := n.Cluster(); c != nil && c.Secrets != nil {
		places, err := readPlacements(ctx, c)
		if err != nil {
			return err
		}
		if p, ok := places[id]; ok && p.Mode == modeOn {
			p.Mode, p.On = modeFollow, nil
			if err := n.publish(ctx, c, p); err != nil {
				return err
			}
		}
	}
	return second(appCompose(ctx, id, "up", "-d", "--remove-orphans"))
}

// roomFor: is there space for a second copy of a folder, and some to spare?
func roomFor(dir string) error {
	size := int64(1 << 30)
	err := filepath.WalkDir(dir, func(_ string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if fi, err := e.Info(); err == nil && fi.Mode().IsRegular() {
			size += fi.Size()
		}
		return nil
	})
	if err != nil {
		return err
	}
	var st unix.Statfs_t
	if err := unix.Statfs(dataDir, &st); err != nil {
		return err
	}
	if free := int64(st.Bavail) * st.Bsize; free < size {
		return fmt.Errorf("the move needs %d GB of free space", size>>30+1)
	}
	return nil
}

// canMigrate: in a cluster the database can be written on the active machine
// only, so the app has to be there.
func (n *Node) canMigrate(c *Cluster, a api.App) error {
	switch {
	case !a.Migrate:
		return errors.New("there is nothing to move")
	case c == nil:
		return nil
	case !ownDatabase(a.ID) || !slices.Contains(allInstalled(), a.ID):
		return errors.New("the app is on another machine; ask that one")
	case !n.leads():
		return errors.New("first place the app on the active machine, or make this one the active machine")
	}
	return nil
}
