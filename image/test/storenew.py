"""Installs apps of the store on a fresh node and uses each like somebody who just got it:
./test.sh store-new [APP...]. The packages come from store/ of this checkout, so a new one
needs no new image. Needs the internet."""
import base64, http.client, io, json, os, pathlib, re, ssl, subprocess, sys, tarfile, time, urllib.parse
from vm import VM, wait

IMAGE, only = sys.argv[1], sys.argv[2:]
STORE = pathlib.Path("/work/store")
began, passed, failed = time.time(), 0, []
vm = VM("storenew" + os.environ.get("PART", ""), IMAGE, ram=int(os.environ.get("RAM", 9216)))
app = lambda args, **k: vm.ssh(f"sudo raitaro app {args} 2>&1", timeout=1500, **k)
secret = lambda id: app(f"password {id}").split()[-1]
ALL = []  # the headers of the last answer, each one
CTX = ssl._create_unverified_context()


def http_(port, path="/", body=None, headers=None, tls=False, form=False, method=None):
    """(status, headers, body) through a tunnel: the port as the home network sees it."""
    c = http.client.HTTPSConnection("127.0.0.1", port, timeout=40, context=CTX) if tls else http.client.HTTPConnection("127.0.0.1", port, timeout=40)
    h = dict(headers or {})
    if form: data = urllib.parse.urlencode(body); h["Content-Type"] = "application/x-www-form-urlencoded"
    elif body is not None: data = json.dumps(body); h["Content-Type"] = "application/json"
    else: data = None
    try:
        c.request(method or ("GET" if body is None else "POST"), path, data, h)
        r = c.getresponse()
        ALL[:] = r.getheaders()
        return r.status, dict(r.getheaders()), r.read(3_000_000).decode(errors="replace")
    except (OSError, http.client.HTTPException) as e:
        return 0, {}, str(e)
    finally:
        c.close()


def basic(user, password): return {"Authorization": "Basic " + base64.b64encode(f"{user}:{password}".encode()).decode()}


def need(what, ok, detail=""):
    if not ok: raise AssertionError(f"{what}: {str(detail)[:1500]}")


# What each app has to do beyond showing its page. p is its password.
def artcraft(g, p):
    need("closed without the password", g("/")[0] == 401); need("open with it", g("/", headers=basic("artcraft", p))[0] == 200)
    need("the shared files", "projects" in vm.ssh("sudo docker exec raitaro-artcraft-desktop-1 ls /"))
    vm.ssh("sudo docker exec -u 1000 raitaro-artcraft-desktop-1 touch /projects/from-artcraft && sudo ls /data/files/from-artcraft")
    need("a desktop runs", wait("desktop", lambda: vm.ssh("sudo docker top raitaro-artcraft-desktop-1 | grep -cE 'openbox|labwc|Xvfb|selkies'", check=False) not in ("", "0"), 60) is not False)
def openclaw(g, p):
    need("the page, through the proxy with https", "<html" in g("/")[2].lower(), g("/"))
    ask = lambda token: g("/tools/invoke", {"tool": "nothing"}, {"Authorization": "Bearer " + token})
    wait("it has started", lambda: ask(p)[0] not in (0, 502, 503), 90)
    need("a wrong token is refused", ask("wrong")[0] == 401, ask("wrong"))
    need("the token opens it", ask(p)[0] in (200, 400, 404), ask(p))
    r = g("/", headers={"Connection": "Upgrade", "Upgrade": "websocket", "Sec-WebSocket-Version": "13", "Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ=="})
    need("websocket", r[0] == 101, r)
def transmission(g, p):
    need("closed without the password", g("/transmission/web/")[0] == 401)
    a = basic("admin", p); r = g("/transmission/rpc", {"method": "session-get"}, a); a["X-Transmission-Session-Id"] = r[1].get("X-Transmission-Session-Id", "")
    r = g("/transmission/rpc", {"method": "session-get"}, a); need("downloads go to the shared files", "/files/Downloads" in r[2], r)
def paperless(g, p):
    r = g("/api/token/", {"username": "admin", "password": p}); need("sign in", r[0] == 200, r)
    a = {"Authorization": "Token " + json.loads(r[2])["token"]}
    vm.ssh("echo 'Invoice number 4711 from the baker' | sudo tee /data/files/Scans/bill.txt >/dev/null; sudo chown 1000:1000 /data/files/Scans/bill.txt")
    wait("the scan is taken in and found", lambda: json.loads(g("/api/documents/?query=baker", headers=a)[2])["count"] == 1, 240)
def stirling_pdf(g, p): need("status", "UP" in g("/api/v1/info/status")[2], g("/api/v1/info/status"))
def audiobookshelf(g, p):
    r = g("/init", {"newRoot": {"username": "root", "password": "test1234"}}); need("first account", r[0] == 200, r)
    need("sign in", g("/login", {"username": "root", "password": "test1234"})[0] == 200)
def navidrome(g, p): r = g("/auth/createAdmin", {"username": "a", "password": "test1234"}); need("first account", r[0] == 200 and "token" in r[2], r)
def actual(g, p):
    r = g("/account/bootstrap", {"password": "test1234"}); need("password set", r[0] == 200 and "token" in r[2], r)
    need("isolated page", {k.lower(): v for k, v in g("/")[1].items()}.get("cross-origin-opener-policy") == "same-origin")
def searxng(g, p):
    r = g("/search?q=bitcoin&format=json"); need("finds something", r[0] == 200 and len(json.loads(r[2])["results"]) > 0, r[2][:300])
def n8n(g, p):
    wait("n8n", lambda: g("/rest/settings")[0] == 200, 120)
    r = g("/rest/owner/setup", {"email": "a@example.com", "firstName": "A", "lastName": "B", "password": "Store-test-1"}); need("first account", r[0] == 200, r)
def memos(g, p): need("healthy", g("/healthz")[0] == 200, g("/healthz"))
def karakeep(g, p):
    r = g("/api/health"); need("healthy", r[0] == 200, r)
    who = {"email": "a@example.com", "password": "Store-test-1"}
    r = g("/api/auth/sign-up/email", {"name": "A", **who}, {"Host": "node.tail1.ts.net:3005", "Origin": "https://node.tail1.ts.net:3005"}); need("first account, under any name of the node", r[0] == 200, r)
    r = g("/api/trpc/apiKeys.exchange", {"json": {"keyName": "t", **who}}); need("a key", r[0] == 200, r)
    a = {"Authorization": "Bearer " + json.loads(r[2])["result"]["data"]["json"]["key"]}
    r = g("/api/v1/bookmarks", {"type": "link", "url": "https://bitcoin.org/en/"}, a); need("takes a link", r[0] in (200, 201), r)
    id = json.loads(r[2])["id"]
    wait("the page is fetched", lambda: json.loads(g(f"/api/v1/bookmarks/{id}", headers=a)[2])["content"].get("title"), 90)
    wait("its picture is taken by the browser", lambda: any(x["assetType"] == "screenshot" for x in json.loads(g(f"/api/v1/bookmarks/{id}", headers=a)[2])["assets"]), 90)
    wait("the search finds it", lambda: json.loads(g("/api/v1/bookmarks/search?q=bitcoin", headers=a)[2])["bookmarks"], 60)
def mealie(g, p): r = g("/api/auth/token", {"username": "changeme@example.com", "password": "MyPassword"}, form=True); need("first sign in", r[0] == 200, r)
def syncthing(g, p):
    need("closed without the password", g("/rest/system/status")[0] == 403)
    sign = lambda q: g("/rest/noauth/auth/password", {"username": "admin", "password": q})[0]
    need("open with it", sign("wrong") == 403 and sign(p) in (200, 204), sign(p))
def it_tools(g, p): pass
def freshrss(g, p):
    r = g("/api/greader.php/accounts/ClientLogin", {"Email": "admin", "Passwd": p}, form=True); need("api sign in", r[0] == 200 and "Auth=" in r[2], r)
    a = {"Authorization": "GoogleLogin auth=" + r[2].split("Auth=")[1].split()[0]}
    r = g("/api/greader.php/reader/api/0/subscription/quickadd", {"quickadd": "https://bitcoinops.org/feed.xml"}, a, form=True); need("takes a feed", r[0] == 200 and '"numResults":1' in r[2].replace(" ", ""), r)
def changedetection(g, p): pass
def ntfy(g, p):
    need("closed without the password", g("/test", {"a": 1})[0] == 403); a = basic("admin", p)
    need("sends", g("/test", {"a": 1}, a)[0] == 200); need("receives", '"event":"message"' in g("/test/json?poll=1", headers=a)[2])
def romm(g, p): r = g("/api/heartbeat"); need("healthy", r[0] == 200, r)
def forgejo(g, p): r = g("/api/v1/version"); need("api", r[0] == 200, r); need("the page knows its address", "http://localhost:3000" not in g("/")[2])
def trilium(g, p): r = g("/api/health-check"); need("healthy", r[0] == 200, r)
def metube(g, p): need("version", g("/version")[0] == 200); vm.ssh("sudo docker exec raitaro-metube-web-1 sh -c 'touch /files/Videos/x || mkdir -p /files/Videos'")

def komga(g, p):
    r = g("/api/v1/claim", {}, {"X-Komga-Email": "a@example.com", "X-Komga-Password": "test1234"}); need("first account", r[0] == 200, r)
    vm.ssh("sudo mkdir -p /data/files/Comics && sudo chown 1000:1000 /data/files/Comics")
    r = g("/api/v1/filesystem", {"path": "/data"}, basic("a@example.com", "test1234")); need("sees the shared files", "Comics" in r[2], r)
def homebox(g, p):
    r = g("/api/v1/users/register", {"name": "a", "email": "a@example.com", "password": "Store-test-1"}); need("first account", r[0] in (200, 204), r)
    r = g("/api/v1/users/login", {"username": "a@example.com", "password": "Store-test-1"}); need("sign in", r[0] == 200 and "token" in r[2], r)
def wallos(g, p):
    r = g("/registration.php"); need("first account", r[0] == 200 and "password" in r[2], r)
    need("the database can be written", vm.ssh("sudo docker exec raitaro-wallos-web-1 sh -c 'ls -s db/wallos.db'").split()[0] != "0")
def firefly_iii(g, p):
    r = g("/register"); need("first account", r[0] == 200 and "password_confirmation" in r[2], r)
    token = vm.ssh("sudo docker exec raitaro-firefly-iii-web-1 sh -c 'echo $KEY | cut -c33-64'").strip()
    r = g("/api/v1/cron/" + token); need("the nightly job", r[0] == 200 and "recurring_transactions" in r[2], r)
def linkwarden(g, p):
    r = g("/api/v1/users", {"name": "a", "username": "tester", "password": "test1234"}); need("first account", r[0] in (200, 201), r)
    r = g("/api/v1/session", {"username": "tester", "password": "test1234"}); need("sign in", r[0] == 200, r)
    a = {"Authorization": "Bearer " + json.loads(r[2])["response"]["token"]}
    r = g("/api/v1/links", {"url": "https://example.com", "type": "url"}, a); need("takes a link", r[0] == 200, r); id = json.loads(r[2])["response"]["id"]
    def kept():
        global last; last = g(f"/api/v1/links/{id}", headers=a)[2]; x = json.loads(last)["response"]
        return (x.get("readable") or "").endswith(".json") or (x.get("image") or "").startswith("archives")
    try: wait("a copy of the page", kept, 200)
    except TimeoutError: need("a copy of the page", False, last)
def bookstack(g, p):
    r = g("/login"); need("sign-in page", r[0] == 200 and 'name="_token"' in r[2], r)
    cookie = "; ".join(x.split(";")[0] for x in http_cookies(g, "/login")); r = g("/login", headers={"Cookie": cookie})
    r = g("/login", {"_token": re.search(r'name="_token" value="([^"]+)"', r[2])[1], "email": "admin@admin.com", "password": "password"}, {"Cookie": cookie}, form=True)
    need("the first sign-in of the description", r[0] == 302 and not r[1].get("Location", r[1].get("location", "")).endswith("/login"), r[:2])
def vikunja(g, p):
    r = g("/api/v1/register", {"username": "tester", "email": "a@example.com", "password": "Store-test-1"}); need("account", r[0] == 200, r)
    r = g("/api/v1/login", {"username": "tester", "password": "Store-test-1"}); need("sign in", r[0] == 200 and "token" in r[2], r)
def excalidraw(g, p): need("page", "excalidraw" in g("/")[2].lower())
def grafana(g, p): r = g("/api/org", headers=basic("admin", p)); need("sign in", r[0] == 200, r); need("closed without", g("/api/org")[0] == 401)
def convertx(g, p):
    need("first account", g("/setup")[0] == 200); r = g("/register", {"email": "a@example.com", "password": "Store-test-1"}, form=True); need("account", r[0] in (200, 302), r)
    r = g("/register", {"email": "b@example.com", "password": "Store-test-1"}, form=True); need("no second one", "auth=" not in str(r[1]).lower(), r[:2])
def kimai(g, p):
    r = g("/en/login"); need("sign-in page", r[0] == 200 and "_csrf_token" in r[2], r)
    time.sleep(5)  # its password is set in the background
    cookie = "; ".join(x.split(";")[0] for x in http_cookies(g, "/en/login")); r = g("/en/login", headers={"Cookie": cookie})
    r = g("/en/login_check", {"_username": "admin", "_password": p, "_csrf_token": re.search(r'name="_csrf_token"[^>]*value="([^"]+)"', r[2])[1]}, {"Cookie": cookie, "Origin": "http://127.0.0.1:8093"}, form=True)
    need("sign in", r[0] == 302 and "login" not in {k.lower(): v for k, v in r[1].items()}.get("location", "login"), (r[:2], vm.ssh("sudo docker logs raitaro-kimai-web-1 2>&1 | grep -iE 'user|error|password' | tail; sudo docker exec raitaro-kimai-web-1 /opt/kimai/bin/console kimai:user:list 2>&1", check=False)[:450]))
def openwerkstatt(g, p):
    need("closed without the password", g("/api/list/kunden")[0] == 401, g("/api/list/kunden")); need("a wrong one is refused", g("/api/login", {"user": "admin", "pass": "wrong"})[0] == 401)
    def sign_in(more=""):
        r = g("/api/login", {"user": "admin", "pass": p}, {"Cookie": more} if more else None); need("sign in", r[0] == 200, r)
        return {"Cookie": r[1]["Set-Cookie"].split(";")[0] + ("; " + more if more else "")}
    a = sign_in(); r = g("/api/rec/kunden", {"NAME": "Store test"}, a); need("a customer", r[0] == 200 and "Store test" in r[2], r)
    r = g("/api/mandanten", {"name": "Second"}, a); need("a second company", r[0] == 200, r)
    two = "sw_mandant=2"; r = g("/api/session", headers={"Cookie": two}); need("it is closed, too", '"loginRequired":true' in r[2] and '"mandant":2' in r[2], r)
    need("closed without the password", g("/api/list/kunden", headers={"Cookie": two})[0] == 401); need("and opens with it", g("/api/list/kunden", headers=sign_in(two))[0] == 200)
    r = g("/api/sicherung", headers=a); need("a backup", r[0] == 200 and len(r[2]) > 1000, r[:2])
    vm.ssh("sudo docker restart raitaro-openwerkstatt-web-1"); wait("back again", lambda: g("/api/session")[0] == 200, 60)
    need("a restart keeps it closed", g("/api/list/kunden")[0] == 401); need("and the customer", "Store test" in g("/api/list/kunden", headers=sign_in())[2])
def buchlover(g, p):
    a = basic("admin", p); need("closed without the password", g("/")[0] == 401 and g("/api/books")[0] == 401 and g("/api/books", {"title": "x"})[0] == 401, g("/"))
    need("a wrong one is refused", g("/api/meta", headers=basic("admin", "wrong"))[0] == 401); need("the page", "Buchlover" in g("/", headers=a)[2])
    r = g("/api/books", {"title": "Store test"}, a); need("a book", r[0] == 200, r)
    m = json.loads(g("/api/meta", headers=a)[2]); need("it does not ask for updates", m["total"] == 1 and m["settings"]["update_check"] == "Nein", m["settings"])
    r = g("/api/lookup?q=9780141439518", headers=a); need("finds a book on the internet", r[0] == 200 and "Austen" in r[2], r)
    r = g("/api/fs?path=/ebooks", headers=a); need("sees the shared files", r[0] == 200, r)
    r = g("/api/backup", {}, a); need("a backup", r[0] == 200 and "/data/backup" in r[2], r)
    vm.ssh("sudo docker restart raitaro-buchlover-web-1"); wait("back again", lambda: g("/")[0] == 401, 60)
    need("a restart keeps the book", "Store test" in g("/api/books", headers=a)[2]); wait("healthy", lambda: "healthy" in vm.ssh("sudo docker inspect -f '{{.State.Health.Status}}' raitaro-buchlover-web-1").split(), 90)
def ghostfolio(g, p):
    r = g("/api/v1/user", {}); need("first account", r[0] == 201 and "ADMIN" in r[2], r); a = {"Authorization": "Bearer " + json.loads(r[2])["authToken"]}
    r = g("/api/v1/symbol/lookup?query=apple", headers=a); need("finds a share", "AAPL" in r[2], r)


def http_cookies(g, path):
    """All cookies of an answer; the dict of http_ keeps one of each header."""
    g(path); return [v for k, v in ALL if k.lower() == "set-cookie"]


def key(id): return re.search("<ApiKey>(.+?)<", vm.ssh(f"sudo docker exec raitaro-{id}-web-1 cat /config/config.xml"))[1]
def radarr(g, p, id="radarr", what="movie", folder="Films"):
    a = {"X-Api-Key": key(id)}; r = g("/api/v3/system/status", headers=a); need("api", r[0] == 200, r)
    vm.ssh(f"sudo mkdir -p /data/files/{folder} && sudo chown 1000:1000 /data/files/{folder}")
    r = g("/api/v3/rootfolder", {"path": f"/files/{folder}"}, a); need("a folder of the shared files", r[0] == 201, r)
    r = g(f"/api/v3/{'movie' if what == 'movie' else 'series'}/lookup?term={'inception' if what == 'movie' else 'firefly'}", headers=a); need("finds something on the internet", r[0] == 200 and "title" in r[2], r)
def sonarr(g, p): radarr(g, p, "sonarr", "series", "Series")
def prowlarr(g, p):
    a = {"X-Api-Key": key("prowlarr")}; r = g("/api/v1/system/status", headers=a); need("api", r[0] == 200, r)
    wait("the list of search places comes from the internet", lambda: g("/api/v1/indexer/schema", headers=a)[2].count("\"indexerUrls\"") > 100, 120)
def seerr(g, p): r = g("/api/v1/settings/public"); need("api", r[0] == 200 and '"initialized":false' in r[2], r)


def add(id):
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w") as t: t.add(STORE / id, id)
    subprocess.run(["ssh", "-i", str(vm.key), "-p", str(vm.ssh_port), "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", "-o", "LogLevel=ERROR",
                    "raitaro@127.0.0.1", "sudo raitaro app add -"], input=buf.getvalue(), check=True, capture_output=True)


def media():
    """The apps with "media" find each other, and nothing else."""
    global passed
    ports = {"transmission": 9091, "jellyfin": 8096, "radarr": 7878, "sonarr": 8989, "prowlarr": 9696, "seerr": 5055, "memos": 5230}
    for id in ports: add(id); app(f"install {id}")
    tunnel = subprocess.Popen(["ssh", "-N", "-i", str(vm.key), "-p", str(vm.ssh_port), "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", "-o", "LogLevel=ERROR"]
                              + [x for p in ports.values() for x in ("-L", f"{p}:127.0.0.1:{p}")] + ["raitaro@127.0.0.1"])
    try:
        for id, port in ports.items(): wait(f"{id} answers", lambda: http_(port)[0] in (200, 301, 302, 303, 307, 308, 401, 403), 300)
        fields = lambda **k: [{"name": a, "value": b} for a, b in k.items()]
        keys = {id: key(id) for id in ("radarr", "sonarr", "prowlarr")}
        for id, cat in (("radarr", "movieCategory"), ("sonarr", "tvCategory")):
            body = {"enable": True, "protocol": "torrent", "priority": 1, "name": "Transmission", "implementation": "Transmission", "configContract": "TransmissionSettings", "tags": [],
                    "fields": fields(host="transmission", port=9091, useSsl=False, urlBase="/transmission/", username="admin", password=secret("transmission"), **{cat: id})}
            r = http_(ports[id], "/api/v3/downloadclient", body, {"X-Api-Key": keys[id]}); need(f"{id} takes Transmission", r[0] == 201, r)
            r = http_(ports["prowlarr"], "/api/v1/applications", {"name": id, "syncLevel": "fullSync", "implementation": id.title(), "configContract": id.title() + "Settings", "tags": [],
                      "fields": fields(prowlarrUrl="http://prowlarr:9696", baseUrl=f"http://{id}:{ports[id]}", apiKey=keys[id], syncCategories=[2000] if id == "radarr" else [5000])}, {"X-Api-Key": keys["prowlarr"]})
            need(f"Prowlarr takes {id}", r[0] == 201, r)
            r = http_(ports[id], "/api/v3/health", headers={"X-Api-Key": keys[id]}); need(f"{id} does not complain about Transmission", "Transmission" not in r[2], r)
        wait("jellyfin is ready", lambda: http_(8096, "/Startup/User")[0] == 200, 120)
        http_(8096, "/Startup/Configuration", {"UICulture": "en-US", "MetadataCountryCode": "US", "PreferredMetadataLanguage": "en"})
        r = http_(8096, "/Startup/User", {"Name": "tester", "Password": "test1234"}); need("jellyfin's first account", r[0] == 204, r)
        need("jellyfin is set up", http_(8096, "/Startup/Complete", {})[0] == 204)
        r = http_(5055, "/api/v1/auth/jellyfin", {"username": "tester", "password": "test1234", "hostname": "jellyfin", "port": 8096, "useSsl": False, "urlBase": "", "serverType": 2, "email": "a@example.com"})
        need("Seerr signs in with Jellyfin", r[0] == 200, r); cookie = {"Cookie": {k.lower(): v for k, v in r[1].items()}["set-cookie"].split(";")[0]}
        r = http_(5055, "/api/v1/settings/radarr/test", {"hostname": "radarr", "port": 7878, "apiKey": keys["radarr"], "useSsl": False}, cookie); need("Seerr reaches Radarr", r[0] == 200 and "profiles" in r[2], r)
        r = http_(5055, "/api/v1/discover/trending", headers=cookie); need("Seerr finds films on the internet", r[0] == 200 and "title" in r[2], r)
        # and nothing else: another app, the node on any of its addresses, the ways the others have
        inside = lambda box, to: vm.ssh(f"sudo docker exec raitaro-{box}-web-1 sh -c 'curl --noproxy \"*\" -sk -m 4 -o /dev/null -w %{{http_code}} {to} || true'", check=False).strip()
        need("this way of asking works", inside("radarr", "http://transmission:9091/") in ("401", "301"), inside("radarr", "http://transmission:9091/"))
        net = lambda id: vm.ssh("sudo docker inspect -f '{{range $k, $v := .NetworkSettings.Networks}}{{$k}}={{$v.IPAddress}} {{end}}' raitaro-%s-web-1" % id).split()
        memos = next(x.split("=")[1] for x in net("memos")); need("a stranger is not in the network", "raitaro-media" not in str(net("memos")))
        own = next(x.split("=")[1] for x in net("transmission") if not x.startswith("raitaro-media"))
        for to in (f"http://{memos}:5230/", f"http://{own}:9091/", "http://10.214.0.1:7878/", "http://10.214.0.1:3128/", "https://10.214.0.1/", "http://10.214.0.1:22/", "https://10.0.2.15/", "http://1.1.1.1/"):
            need(f"radarr does not reach {to}", inside("radarr", to) == "000", inside("radarr", to))
        need("memos does not reach the media apps", vm.ssh(f"sudo docker exec raitaro-memos-web-1 sh -c 'wget -T 4 -qO- http://{next(x.split('=')[1] for x in net('radarr') if x.startswith('raitaro-media'))}:7878/ping || echo no'", check=False).strip().endswith("no"))
        app("remove transmission"); wait("radarr goes on without it", lambda: http_(7878, "/ping")[0] == 200, 30)
        vm.ssh("sudo reboot", check=False); time.sleep(15); vm.wait_ssh()
        global last; last = ""
        def again():
            global last; last = {to: inside("radarr", to) for to in ("http://sonarr:8989/ping", "http://prowlarr:9696/ping", "http://seerr:5055/api/v1/status", "http://jellyfin:8096/health")}
            return last["http://prowlarr:9696/ping"] == "200" and last["http://jellyfin:8096/health"] == "200"
        try: wait("they find each other after a restart of the node", again, 200)
        except TimeoutError: need("they find each other after a restart of the node", False, (last, vm.ssh("sudo docker ps -a --format '{{.Names}} {{.Status}}'; sudo docker network ls; ip -br a | grep rta; sudo docker inspect -f '{{json .NetworkSettings.Networks}}' raitaro-radarr-web-1 | cut -c1-900", check=False)))
        passed += 1; print(f"ok   {time.time() - began:5.0f}s the media apps find each other and nothing else", flush=True)
    finally:
        tunnel.kill()

NEW = ["artcraft", "openclaw", "transmission", "paperless", "stirling-pdf", "audiobookshelf", "navidrome", "actual", "searxng", "n8n", "memos",
       "karakeep", "mealie", "syncthing", "it-tools", "freshrss", "changedetection", "ntfy", "romm", "forgejo", "trilium", "metube", "komga", "homebox", "wallos", "firefly-iii", "linkwarden", "bookstack",
       "vikunja", "excalidraw", "grafana", "convertx", "kimai", "openwerkstatt", "buchlover", "ghostfolio", "radarr", "sonarr", "prowlarr", "seerr", "media"]  # media last: it leaves them installed


def try_app(id):
    global passed
    yml = (STORE / id / "app.yml").read_text()
    port, tls = int(re.search(r"\{ port: (\d+)", yml)[1]), "https: true" in yml
    add(id)
    start = time.time()
    app(f"install {id}")
    pulled = time.time() - start
    tunnel = subprocess.Popen(["ssh", "-N", "-i", str(vm.key), "-p", str(vm.ssh_port), "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", "-o", "LogLevel=ERROR",
                               "-L", f"{port}:127.0.0.1:{port}", "raitaro@127.0.0.1"])
    try:
        g = lambda path="/", body=None, headers=None, **k: http_(port, path, body, headers, tls=tls, **k)
        wait(f"{id} answers", lambda: g()[0] in (200, 301, 302, 303, 307, 308, 401, 403), 300)
        up = time.time() - start - pulled
        globals()[id.replace("-", "_")](g, secret(id) if "\nlogin:" in yml else "")
        count = lambda: vm.ssh(f"sudo docker ps -a --filter name=raitaro-{id}- --format '{{{{.Names}}}}' | xargs sudo docker inspect -f '{{{{.Name}}}} {{{{.RestartCount}}}} {{{{.State.Status}}}}'")
        before = count(); time.sleep(8)
        need("nothing starts again and again", before == count() and "exited" not in before and "restarting" not in before, before + " / " + count())
        mem = vm.ssh(f"sudo docker stats --no-stream --format '{{{{.Name}}}} {{{{.MemUsage}}}}' | grep raitaro-{id}- | awk '{{print $1\"=\"$2}}'").replace(f"raitaro-{id}-", "").split()
        app(f"restart {id}"); wait(f"{id} answers after a restart", lambda: g()[0] in (200, 301, 302, 303, 307, 308, 401, 403), 200)
        passed += 1
        print(f"ok   {time.time() - began:5.0f}s {id}: install {pulled:.0f}s, start {up:.0f}s, {' '.join(mem)}", flush=True)
    except Exception as e:
        failed.append(id)
        logs = vm.ssh(f"for c in $(sudo docker ps -aq --filter name=raitaro-{id}-); do sudo docker inspect -f '== {{{{.Name}}}} {{{{.State.Status}}}} {{{{.RestartCount}}}}' $c; sudo docker logs --tail 25 $c 2>&1 | cut -c1-260; done", check=False)
        print(f"FAIL {time.time() - began:5.0f}s {id}: {type(e).__name__} {e}\n{logs}\n", flush=True)
    finally:
        tunnel.kill()
        app(f"remove {id}", check=False)
        vm.ssh("sudo docker image prune -af >/dev/null 2>&1", check=False, timeout=200)


vm.start(); vm.wait_ssh()
vm.ssh("raitaro setup --chain prune --network regtest --name node")
wait("wallet", lambda: json.loads(vm.ssh("raitaro status --json", timeout=20))["lightning"]["state"] == "no-wallet", 180)
for id in only or NEW:
    try: media() if id == "media" else try_app(id)
    except Exception as e: failed.append(id); print(f"FAIL {time.time() - began:5.0f}s {id}: {e}", flush=True)
vm.stop()
print(f"{passed} apps passed, failed: {failed or 'none'}")
sys.exit(1 if failed else 0)
