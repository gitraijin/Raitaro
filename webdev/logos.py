#!/usr/bin/env python3
"""Puts the projects' own logos (webdev/logos/) on the tiles of the desktop:
webdev/logos.py writes node/internal/server/web/icons/ID.svg for the apps of
the image and store/ID/icon.svg for the packages. art.py draws the rest."""
import base64, pathlib, re

HERE = pathlib.Path(__file__).resolve().parent
ROOT = HERE.parent
WEB = ROOT / "node/internal/server/web/icons"


def tile(ground, body, line="#fff", defs=""):
    return ('<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100">'
            f'<defs><clipPath id="tile"><rect width="100" height="100" rx="24"/></clipPath>{defs}</defs>'
            f'<g clip-path="url(#tile)"><rect width="100" height="100" fill="{ground}"/>{body}</g>'
            f'<rect x=".75" y=".75" width="98.5" height="98.5" rx="23.3" fill="none" stroke="{line}" stroke-opacity=".22" stroke-width="1.5"/></svg>\n')


def logo(name, size, view=None):
    """The logo in a box of that size in the middle of the tile."""
    at = f'x="{50 - size / 2:g}" y="{50 - size / 2:g}" width="{size}" height="{size}"'
    png = HERE / "logos" / f"{name}.png"
    if png.exists():
        return f'<image {at} href="data:image/png;base64,{base64.b64encode(png.read_bytes()).decode()}"/>'
    text = (HERE / "logos" / f"{name}.svg").read_text()
    text = re.sub(r"<\?xml.*?\?>|<!DOCTYPE.*?>|<!--.*?-->", "", text, flags=re.S).strip()
    head, rest = re.match(r"<svg\b(.*?)>(.*)", text, re.S).groups()
    head = re.sub(r'\s(?:width|height|x|y|xmlns|role|id|version)="[^"]*"', "", head)
    if view:
        head = re.sub(r'viewBox="[^"]*"', f'viewBox="{view}"', head)
    return f"<svg {at}{head}>{rest}"


def grad(id, a, b):
    return f'<linearGradient id="{id}" x2="1" y2="1"><stop stop-color="{a}"/><stop offset="1" stop-color="{b}"/></linearGradient>'


# ThunderHub: a chip, as in its page.
THUNDERHUB = ('<g transform="translate(20 20) scale(2.5)" fill="none" stroke="#6284e4" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">'
              '<rect x="4" y="4" width="16" height="16" rx="2"/><rect x="9" y="9" width="6" height="6"/>'
              '<path d="M9 1V4M15 1V4M9 20V23M15 20V23M20 9H23M20 14H23M1 9H4M1 14H4"/></g>')
# LNDg: three arrows around a bolt.
ARROW = '<path d="M50 23 A27 27 0 0 1 75.400 59.200" fill="none" stroke="#fff" stroke-width="4.600" stroke-linecap="round"/><path d="M52 14.500 V31.500 L39.500 23Z" fill="#fff" stroke="#fff" stroke-width="1.500" stroke-linejoin="round"/>'
LNDG = ("".join(f'<g transform="rotate({r} 50 50)">{ARROW}</g>' for r in (10, 130, 250))
        + '<path d="M55.500 34 L38 53 H48 L43.500 66 L62 47 H52Z" fill="url(#bolt)"/>')

APPS = {
    "btcpay": tile("#fff", logo("btcpay", 70), "#000"),
    "thunderhub": tile("#12141f", THUNDERHUB),
    "tailscale": tile("#fff", logo("tailscale", 58), "#000"),
    "monitoring": tile("#fff", logo("prometheus", 70), "#000"),
    "rtl": tile("#5e35b1", logo("rtl", 84)),
    "lndg": tile("url(#sky)", LNDG, defs=grad("sky", "#049de8", "#8bfdf2") + grad("bolt", "#ffe14d", "#ffab8a")),
}
STORE = {
    "mempool": tile("#1d1f31", logo("mempool", 100)),
    "public-pool": tile("#fff", logo("public-pool", 88), "#000"),
    "files": tile("#141d24", logo("files", 104)),
    "immich": tile("#fff", logo("immich", 92), "#000"),
    "nextcloud": tile("#0082c9", logo("nextcloud", 78)),
    "jellyfin": tile("#0b0f1a", logo("jellyfin", 68)),
    "uptime-kuma": tile("#0d1117", logo("uptime-kuma", 76)),
    "pihole": tile("#fff", logo("pihole", 76), "#000"),
    "opencode": tile("#131010", logo("opencode", 60)),
    "vaultwarden": tile("#fff", logo("vaultwarden", 78), "#000"),
    "home-assistant": tile("#fff", logo("home-assistant", 62), "#000"),
    "ollama": tile("#fff", logo("ollama", 64), "#000"),
    "hermes": tile("#fff", logo("hermes", 100), "#000"),
    "artcraft": tile("#fff", logo("artcraft", 60), "#000"),
    "transmission": tile("#fff", logo("transmission", 74), "#000"),
    "paperless": tile("#fff", logo("paperless", 66), "#000"),
    "audiobookshelf": tile("#fff", logo("audiobookshelf", 74), "#000"),
    "navidrome": tile("#fff", logo("navidrome", 76), "#000"),
    "searxng": tile("#fff", logo("searxng", 68), "#000"),
    "karakeep": tile("#111827", logo("karakeep", 62)),
    "mealie": tile("#fff", logo("mealie", 72), "#000"),
    "syncthing": tile("#fff", logo("syncthing", 78), "#000"),
    "freshrss": tile("#fff", logo("freshrss", 74), "#000"),
    "changedetection": tile("#fff", logo("changedetection", 72), "#000"),
    "ntfy": tile("#fff", logo("ntfy", 70), "#000"),
    "forgejo": tile("#fff", logo("forgejo", 66), "#000"),
    "trilium": tile("#fff", logo("trilium", 72), "#000"),
    "metube": tile("#fff", logo("metube", 68), "#000"),
    "n8n": tile("#fff", logo("n8n", 74), "#000"),
    "openclaw": tile("#fff", logo("openclaw", 72), "#000"),
    "romm": tile("#1a1033", logo("romm", 78)),
    "actual": tile("#fff", logo("actual", 62), "#000"),
    "memos": tile("#fff", logo("memos", 76), "#000"),
    "stirling-pdf": tile("#fff", logo("stirling-pdf", 70), "#000"),
    "it-tools": tile("#fff", logo("it-tools", 74), "#000"),
    "radarr": tile("#fff", logo("radarr", 70), "#000"),
    "sonarr": tile("#fff", logo("sonarr", 72), "#000"),
    "prowlarr": tile("#fff", logo("prowlarr", 72), "#000"),
    "seerr": tile("#fff", logo("seerr", 76), "#000"),
    "komga": tile("#fff", logo("komga", 72), "#000"),
    "homebox": tile("#fff", logo("homebox", 74), "#000"),
    "wallos": tile("#fff", logo("wallos", 74), "#000"),
    "firefly-iii": tile("#fff", logo("firefly-iii", 68), "#000"),
    "linkwarden": tile("#fff", logo("linkwarden", 72), "#000"),
    "bookstack": tile("#fff", logo("bookstack", 66), "#000"),
    "vikunja": tile("#fff", logo("vikunja", 72), "#000"),
    "excalidraw": tile("#fff", logo("excalidraw", 72), "#000"),
    "grafana": tile("#fff", logo("grafana", 70), "#000"),
    "convertx": tile("#fff", logo("convertx", 74), "#000"),
    "kimai": tile("#fff", logo("kimai", 72), "#000"),
    "openwerkstatt": tile("#1e5aa8", logo("openwerkstatt", 100)),
    "buchlover": tile("#fff", logo("buchlover", 84), "#000"),
    "ghostfolio": tile("#fff", logo("ghostfolio", 66), "#000"),
}
for id, text in APPS.items():
    (WEB / f"{id}.svg").write_text(text)
for id, text in STORE.items():
    (ROOT / "store" / id / "icon.svg").write_text(text)
