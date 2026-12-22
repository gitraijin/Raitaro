#!/usr/bin/env python3
"""Draws the wallpapers of the web desktop and the icons of apps that have no
logo of their own (all our own work; logos.py makes the other tiles):
webdev/art.py writes node/internal/server/web/{wall,icons}/*.svg."""
import math, pathlib, random

WEB = pathlib.Path(__file__).resolve().parent.parent / "node/internal/server/web"
W, H = 1600, 1000


def ridge(seed, base, height, peaks, rough=0.5):
    """A mountain line: broad peaks (x, height 0..1, width) plus fractal detail."""
    rnd = random.Random(seed)
    pts = [0.0, 0.0]
    amp = 1.0
    for _ in range(7):
        amp *= rough
        nxt = []
        for a, b in zip(pts, pts[1:]):
            nxt += [a, (a + b) / 2 + rnd.uniform(-amp, amp)]
        pts = nxt + [pts[-1]]
    out = []
    for i, p in enumerate(pts):
        x = i / (len(pts) - 1)
        up = max((h * max(0, 1 - abs(x - c) / w) ** 1.25 for c, h, w in peaks), default=0)
        out.append((x * W, base - height * (up + 0.13 * p)))
    return out


def poly(pts, fill, extra=""):
    d = "M0 %d " % H + " ".join("L%.0f %.0f" % p for p in pts) + " L%d %d Z" % (W, H)
    return f'<path d="{d}" fill="{fill}"{extra}/>'


def cloud(x, y, w, fill, opacity, rows=4, seed=1):
    """Suyari-gasumi, the mist bands of Japanese prints: stacked round bars."""
    rnd = random.Random(seed)
    h, out = 26, []
    for r in range(rows):
        rw = w * rnd.uniform(0.45, 1)
        rx = x + (w - rw) * rnd.random()
        out.append(f'<rect x="{rx:.0f}" y="{y + r * h:.0f}" width="{rw:.0f}" height="{h + 1}" rx="{h / 2:.0f}"/>')
    return f'<g fill="{fill}" opacity="{opacity}">' + "".join(out) + "</g>"


def grad(id, stops, x2=0, y2=1):
    s = "".join(f'<stop offset="{o}" stop-color="{c}"/>' for o, c in stops)
    return f'<linearGradient id="{id}" x1="0" y1="0" x2="{x2}" y2="{y2}">{s}</linearGradient>'


def svg(name, defs, body):
    (WEB / "wall" / f"{name}.svg").write_text(
        f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {W} {H}" preserveAspectRatio="xMaxYMax slice">'
        f"<defs>{defs}</defs>{body}</svg>\n")


def scene(name, sky, disc, disc_at, ridges, mist, bolt=None, stars=0, snow="#fff"):
    dx, dy, dr = disc_at
    defs = grad("s", sky) + "".join(grad(f"r{i}", [(0, a), (1, b)]) for i, (a, b) in enumerate(ridges))
    b = f'<rect width="{W}" height="{H}" fill="url(#s)"/>'
    rnd = random.Random(5)
    for _ in range(stars):
        b += f'<circle cx="{rnd.uniform(0, W):.0f}" cy="{rnd.uniform(0, H * .5):.0f}" r="{rnd.uniform(.6, 1.7):.1f}" fill="#fff" opacity="{rnd.uniform(.2, .7):.2f}"/>'
    b += f'<circle cx="{dx}" cy="{dy}" r="{dr}" fill="{disc}"/>'
    b += cloud(930, 215, 560, mist, .5, 3, 3) + cloud(180, 120, 420, mist, .28, 3, 8)
    if bolt:
        pts = "1010,250 962,372 1004,378 948,486 988,492 930,640"
        b += f'<g fill="none" stroke="{bolt}" stroke-linejoin="round" stroke-linecap="round"><polyline points="{pts}" stroke-width="16" opacity=".16"/><polyline points="{pts}" stroke-width="4.5"/><polyline points="988,418 1040,470 1030,520" stroke-width="2.5" opacity=".8"/></g>'
    # The lone volcano with a snow cap, drawn clean, not fractal.
    b += '<path d="M640 860 C850 760 985 560 1090 432 Q1110 420 1128 424 L1172 420 Q1192 420 1210 432 C1310 560 1440 750 1640 840 L1640 1000 L640 1000Z" fill="url(#r0)"/>'
    b += f'<path d="M1090 432 Q1110 420 1128 424 L1172 420 Q1192 420 1210 432 L1286 530 L1250 520 L1262 580 L1216 528 L1196 604 L1166 534 L1140 588 L1118 530 L1080 572 L1070 520 L1016 536Z" fill="{snow}" opacity=".88"/>'
    b += cloud(860, 640, 760, mist, .62, 3, 12) + cloud(60, 600, 520, mist, .34, 3, 21)
    b += poly(ridge(11, 800, 210, [(.12, .8, .3), (.52, .35, .25), (.95, .55, .25)]), "url(#r1)")
    b += cloud(420, 800, 700, mist, .3, 2, 31)
    b += poly(ridge(23, 900, 190, [(.3, .55, .3), (.8, .75, .32)]), "url(#r2)")
    b += poly(ridge(37, 985, 150, [(.05, .6, .3), (.55, .4, .3)]), "url(#r3)")
    svg(name, defs, b)


scene("storm", [(0, "#090b1a"), (.45, "#1c2048"), (.72, "#4a3a6b"), (1, "#a4604f")], "#fdd04c", (1270, 300, 96),
      [("#2a2d58", "#4b3f6d"), ("#20234a", "#191b3a"), ("#141630", "#0f1126"), ("#0a0b18", "#07080f")],
      "#8f86b8", bolt="#fff3c4", stars=90, snow="#cfd2ee")
scene("dawn", [(0, "#27406b"), (.4, "#8a7ba0"), (.68, "#e79a7d"), (1, "#f9d29a")], "#e2492f", (1330, 330, 110),
      [("#4d5b8c", "#a07f98"), ("#45507a", "#5a5679"), ("#2c3558", "#262d4b"), ("#161b31", "#10142a")],
      "#fbe5cf", snow="#fdf3ea")
scene("forest", [(0, "#0a1f22"), (.5, "#17494a"), (.8, "#4f8474"), (1, "#b9c58e")], "#f0ead2", (1290, 290, 88),
      [("#1f5553", "#4b8272"), ("#174442", "#12383a"), ("#0d2b2d", "#0a2325"), ("#061618", "#041012")],
      "#cfe3cd", stars=30, snow="#e9f2e4")
scene("umi", [(0, "#041226"), (.45, "#0b2f55"), (.75, "#1f6d8f"), (1, "#7cc4c9")], "#e8f4f2", (1300, 270, 84),
      [("#184d74", "#2f7d99"), ("#123a5c", "#0f2f4d"), ("#0b2540", "#081b30"), ("#051324", "#030c18")],
      "#bfe3ea", stars=50, snow="#eaf6fa")
scene("washi", [(0, "#efe6d2"), (.5, "#f4ecdc"), (.8, "#f1dfc4"), (1, "#e9cfa9")], "#c4452a", (1320, 300, 100),
      [("#b9b3a4", "#cfc6b2"), ("#c2b9a5", "#d3c9b3"), ("#cfc5ae", "#ddd3bd"), ("#dbd1ba", "#e7ddc8")],
      "#ffffff", snow="#fffdf7")
scene("sakura", [(0, "#f7dfe8"), (.5, "#fbe9ee"), (.8, "#fbe3d9"), (1, "#f8d2bf")], "#e8658f", (1300, 310, 98),
      [("#c9b2c6", "#dcc3d0"), ("#d5bccb", "#e3cbd5"), ("#e0c8d3", "#ecd7de"), ("#ead5dc", "#f4e3e8")],
      "#ffffff", snow="#fffafc")
svg("ink", grad("s", [(0, "#0b0d14"), (1, "#171a26")]),
    f'<rect width="{W}" height="{H}" fill="url(#s)"/>'
    + "".join(f'<path d="M{1220 + r * .866:.0f} {520 - r / 2:.0f} V{520 + r / 2:.0f} L1220 {520 + r} L{1220 - r * .866:.0f} {520 + r / 2:.0f} V{520 - r / 2:.0f} L1220 {520 - r}Z" fill="none" stroke="#fdd04c" stroke-width="{1.2 + 90 / r:.1f}" opacity="{.1 + 50 / r:.2f}"/>'
              for r in range(150, 1300, 130)))


# --- icons: a tile with a two-tone ground and one plain sign -----------------
def icon(name, a, b, sign):
    (WEB / "icons" / f"{name}.svg").write_text(
        '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100">'
        f'<defs>{grad("g", [(0, a), (1, b)], .35)}</defs>'
        '<rect width="100" height="100" rx="24" fill="url(#g)"/>'
        '<rect x=".75" y=".75" width="98.5" height="98.5" rx="23.3" fill="none" stroke="#fff" stroke-opacity=".22" stroke-width="1.5"/>'
        f'<g fill="none" stroke="#fff" stroke-width="6" stroke-linecap="round" stroke-linejoin="round">{sign}</g></svg>\n')


# a lever on its fulcrum
icon("fulcrum", "#5d8bf4", "#25357e", '<path d="M18 54 L82 38"/><path d="M50 50 L66 78 H34Z" fill="#fff"/><circle cx="26" cy="38" r="8" fill="#fff" stroke="none"/><rect x="68" y="18" width="15" height="15" rx="3" fill="#fff" stroke="none"/>')
# a wallet on a plug
icon("nwc", "#f2a03d", "#a8441b", '<rect x="20" y="24" width="46" height="36" rx="7"/><path d="M66 36 H54 a6 6 0 0 0 0 12 H66" /><path d="M43 60 V68 a9 9 0 0 0 9 9 H80"/><path d="M74 70 L81 77 L74 84"/>')
# an eye that is closed: payments nobody sees
icon("blindbit", "#556079", "#1a2030", '<path d="M18 44 C30 62 70 62 82 44"/><path d="M50 58 V70 M32 54 L26 65 M68 54 L74 65"/><circle cx="50" cy="28" r="6" fill="#fdd04c" stroke="none"/>')
