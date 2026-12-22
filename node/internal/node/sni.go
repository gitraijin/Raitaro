package node

// Host names on 443. raitarod owns port 443 (the node's web app), so apps
// with their own TLS front listen elsewhere -- ThunderHub's Caddy on 8443.
// An app.yml line
//
//	sni: 8443 ${THUNDERHUB_HOST} ${BTCPAY_ADMIN_HOST:-btcpay.raijinhub.com}
//
// asks raitarod to pass TLS connections for those names, unopened, to that
// port: https://thunderhub.raijinhub.com works without ":8443". Only from the
// zones the app opens the port to (its ports: entry), so 443 being open to
// the LAN does not open ThunderHub to the LAN. The ${VAR} come from the
// app's .env, ${VAR:-default} when it is not set there.

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// SNIRoute is a host name passed on to a local port.
type SNIRoute struct {
	Host   string   // lower case
	Port   int      // on 127.0.0.1
	Access []string // zones the connection may come from
}

var (
	sniVarRe  = regexp.MustCompile(`\$\{([A-Z_][A-Z0-9_]*)(:-([^}]*))?\}`)
	sniHostRe = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)
)

// appSNI reads the sni: line of an app.yml with the app's .env values.
func appSNI(id string, manifest []byte, env map[string]string) []SNIRoute {
	ports, err := AppPorts(id, manifest)
	if err != nil {
		return nil
	}
	for _, line := range strings.Split(string(manifest), "\n") {
		if i := strings.Index(line, "#"); i >= 0 {
			line = line[:i]
		}
		v, ok := strings.CutPrefix(line, "sni:")
		if !ok {
			continue
		}
		f := strings.Fields(v)
		if len(f) < 2 {
			return nil
		}
		port, err := strconv.Atoi(f[0])
		if err != nil {
			return nil
		}
		// the port must be one the app opens, and over tcp
		var access []string
		for _, p := range ports {
			if p.Port == port && p.Proto == "tcp" {
				access = p.Access
			}
		}
		if len(access) == 0 {
			return nil
		}
		var routes []SNIRoute
		for _, h := range f[1:] {
			h = strings.ToLower(sniVarRe.ReplaceAllStringFunc(h, func(m string) string {
				s := sniVarRe.FindStringSubmatch(m)
				if val := env[s[1]]; val != "" {
					return val
				}
				return s[3]
			}))
			if sniHostRe.MatchString(h) {
				routes = append(routes, SNIRoute{Host: h, Port: port, Access: slices.Clone(access)})
			}
		}
		return routes
	}
	return nil
}

// readEnv reads KEY=value lines.
func readEnv(path string) map[string]string {
	env := map[string]string{}
	data, err := os.ReadFile(path)
	if err != nil {
		return env
	}
	for _, line := range strings.Split(string(data), "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok && !strings.HasPrefix(k, "#") {
			env[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return env
}

// SNIRoutes are the host names the installed apps want on 443. A name two
// apps claim goes to neither.
func SNIRoutes() []SNIRoute {
	return onlyOnce(append(sniRoutes(appsDir, appConfigRoot), sniRoutes(packagesDir, appConfigRoot)...))
}

func sniRoutes(apps, conf string) []SNIRoute {
	var all []SNIRoute
	for _, id := range installedApps(apps, conf) {
		manifest, err := os.ReadFile(filepath.Join(apps, id, "app.yml"))
		if err != nil {
			continue
		}
		seen := map[string]bool{}
		for _, r := range appSNI(id, manifest, readEnv(filepath.Join(conf, id, ".env"))) {
			if !seen[r.Host] {
				seen[r.Host] = true
				r.Access = reachAccess(r.Access, readReach(conf, id))
				all = append(all, r)
			}
		}
	}
	return all
}

func onlyOnce(all []SNIRoute) []SNIRoute {
	count := map[string]int{}
	for _, r := range all {
		count[r.Host]++
	}
	var routes []SNIRoute
	for _, r := range all {
		if count[r.Host] == 1 {
			routes = append(routes, r)
		}
	}
	return routes
}
