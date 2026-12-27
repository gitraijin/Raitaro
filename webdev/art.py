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



# More pictures; each goes with the colours of one of the themes above (desk.js, WALLS).
def back(sky): return grad("s", sky), f'<rect width="{W}" height="{H}" fill="url(#s)"/>'


def specks(seed, n, top, bottom, fill="#fff", big=1.7, lo=.2, hi=.7):
    rnd = random.Random(seed)
    return "".join(f'<circle cx="{rnd.uniform(0, W):.0f}" cy="{rnd.uniform(top, bottom):.0f}" r="{rnd.uniform(.6, big):.1f}" fill="{fill}" opacity="{rnd.uniform(lo, hi):.2f}"/>' for _ in range(n))


def torii():
    d, b = back([(0, "#1d1838"), (.35, "#6b3a63"), (.6, "#e2725b"), (.7, "#f8b878")])
    d += grad("w", [(0, "#c9665f"), (.4, "#5b355c"), (1, "#17122c")])
    b += specks(3, 40, 0, 260) + '<circle cx="1160" cy="600" r="140" fill="#ffd9a0"/>'
    b += cloud(120, 250, 620, "#f3b7a0", .28, 3, 4) + cloud(1050, 180, 500, "#f3b7a0", .3, 3, 9)
    b += poly(ridge(4, 700, 120, [(.1, .7, .25), (.35, .35, .2)]), "#59375f")
    b += f'<rect y="690" width="{W}" height="310" fill="url(#w)"/>'
    rnd = random.Random(8)
    for i in range(46):  # the sun on the water
        y = 700 + i * 6.4
        w = rnd.uniform(30, 190) * (1 + i / 60)
        b += f'<rect x="{1160 - w / 2 + rnd.uniform(-30, 30):.0f}" y="{y:.0f}" width="{w:.0f}" height="2.6" rx="1.3" fill="#ffe0ad" opacity="{.75 - i / 80:.2f}"/>'
    gate = ('<path d="M850 352 Q1160 392 1470 352 L1462 398 Q1160 430 858 398Z"/><path d="M880 408 Q1160 436 1440 408 L1436 432 Q1160 458 884 432Z"/>'
            '<rect x="900" y="500" width="520" height="30"/><rect x="1138" y="432" width="44" height="70"/>'
            '<path d="M962 420 H1002 L992 760 H944Z"/><path d="M1318 420 H1358 L1376 760 H1328Z"/><rect x="930" y="742" width="76" height="22" rx="4"/><rect x="1314" y="742" width="76" height="22" rx="4"/>')
    b += f'<g fill="#2a1026">{gate}</g><g fill="#2a1026" opacity=".28" transform="matrix(1 0 0 -.55 0 1184)">{gate}</g>'
    svg("torii", d, b)


def neon():
    d, b = back([(0, "#070818"), (.5, "#1c1645"), (.8, "#5b2a78"), (1, "#c04a86")])
    b += specks(6, 70, 0, 420) + '<circle cx="1290" cy="250" r="70" fill="#f7e6ff" opacity=".92"/>'
    rnd = random.Random(12)
    for base, lo, hi, fill, lit in ((1000, 260, 520, "#241a52", .10), (1000, 180, 430, "#17113c", .22), (1000, 90, 300, "#0b0822", .34)):
        x = -20
        while x < W:
            w, h = rnd.randint(60, 130), rnd.randint(lo, hi)
            b += f'<rect x="{x}" y="{base - h}" width="{w}" height="{h}" fill="{fill}"/>'
            if rnd.random() < .3: b += f'<rect x="{x + w // 2 - 2}" y="{base - h - 46}" width="4" height="46" fill="{fill}"/><circle cx="{x + w // 2}" cy="{base - h - 48}" r="3.5" fill="#ff6b8b"/>'
            spots = ""
            for wy in range(base - h + 16, base - 20, 24):
                for wx in range(x + 10, x + w - 14, 18):
                    if rnd.random() < lit: spots += f"M{wx} {wy}h8v11h-8z"
            b += f'<path d="{spots}" fill="{rnd.choice(["#ffd98a", "#ffd98a", "#7fe3ff", "#ff9ad0"])}" opacity="{.35 + lit:.2f}"/>'
            if rnd.random() < .22 and h > 150: b += f'<rect x="{x + w - 16}" y="{base - h + 30}" width="9" height="90" rx="4" fill="{rnd.choice(["#ff5fa8", "#56e0ff", "#fdd04c"])}"/>'
            x += w + rnd.randint(-4, 14)
    svg("neon", d, b)


def aurora():
    d, b = back([(0, "#03101a"), (.5, "#08283a"), (1, "#14505a")])
    d += grad("a", [(0, "#7dffc000"), (.22, "#7dffc0"), (1, "#7dffc000")]) + grad("v", [(0, "#a48bff00"), (.25, "#a48bff"), (1, "#a48bff00")])
    b += specks(9, 130, 0, 620)
    rnd = random.Random(14)
    for fill, y, amp, n in (("v", 60, 70, 130), ("a", 160, 95, 160)):
        for i in range(n):
            x = i * W / n
            top = y + amp * math.sin(x / 225) + amp * .5 * math.sin(x / 97)
            b += f'<rect x="{x:.0f}" y="{top:.0f}" width="{W / n + 5:.0f}" height="{rnd.uniform(260, 430):.0f}" fill="url(#{fill})" opacity="{rnd.uniform(.12, .4):.2f}"/>'
    b += poly(ridge(15, 780, 260, [(.2, .7, .25), (.7, .95, .3)]), "#0c3440") + poly(ridge(16, 880, 170, [(.45, .7, .3), (.95, .8, .25)]), "#072330")
    for i in range(70):  # firs
        x, h = i * 24 + rnd.uniform(-8, 8), rnd.uniform(60, 130)
        b += f'<path d="M{x:.0f} {1000 - h:.0f}l{h * .2:.0f} {h:.0f}h-{h * .4:.0f}z" fill="#02090f"/>'
    svg("aurora", d, b + f'<rect y="975" width="{W}" height="25" fill="#02090f"/>')


def seigaiha():
    """The wave pattern of old kimonos."""
    d, b = back([(0, "#0a2a4d"), (1, "#061327")])
    r = 100
    for row in range(-1, 22):
        for col in range(-1, W // (2 * r) + 2):
            x, y = col * 2 * r + (r if row % 2 else 0), row * r / 2 + 40
            light = .25 + .75 * max(0, 1 - math.hypot(x - 1300, y - 320) / 1100)
            b += f'<g transform="translate({x} {y:.0f})"><circle r="{r}" fill="#0b2c50"/>' + "".join(
                f'<circle r="{q}" fill="none" stroke="#7fd0ea" stroke-width="5" opacity="{light * o:.2f}"/>' for q, o in ((94, .85), (72, .6), (50, .42), (28, .3))) + "</g>"
    svg("seigaiha", d, b)


def bamboo():
    d, b = back([(0, "#6f9a58"), (.4, "#3f7049"), (1, "#0c2620")])
    rnd = random.Random(17)
    for layer, (n, w, fill, line, o) in enumerate(((26, 16, "#4f8250", "#6b9d61", .5), (17, 28, "#2d6040", "#4c8553", .8), (9, 46, "#113227", "#2d5f43", 1))):
        for i in range(n):
            x, lean = (i + rnd.uniform(.1, .9)) * W / n, rnd.uniform(-26, 26)
            b += f'<g opacity="{o}"><path d="M{x:.0f} 1000L{x + lean:.0f} 0h{w}L{x + w:.0f} 1000z" fill="{fill}"/>'
            y = rnd.uniform(0, 120)
            while y < 1000:
                at = x + lean * (1 - y / 1000)
                b += f'<rect x="{at - 2:.0f}" y="{y:.0f}" width="{w + 4}" height="{3 + layer * 2}" rx="2" fill="{line}"/>'
                if rnd.random() < .3:
                    s = rnd.choice((-1, 1)); lx = at + (w if s > 0 else 0)
                    for k in range(3): b += f'<path d="M{lx:.0f} {y:.0f}q{s * (40 + 14 * k)} {-34 + 26 * k} {s * (92 + 12 * k)} {-6 + 34 * k}q{s * -50} {4 + 4 * k} {s * -(92 + 12 * k)} {6 - 34 * k}z" fill="{line}"/>'
                y += rnd.uniform(120, 200)
            b += "</g>"
    svg("bamboo", d, b)


def lanterns():
    d, b = back([(0, "#120a22"), (.6, "#3a1838"), (1, "#7a2e3a")])
    d += '<radialGradient id="g"><stop offset="0" stop-color="#ffb45e" stop-opacity=".6"/><stop offset="1" stop-color="#ffb45e" stop-opacity="0"/></radialGradient>' + grad("l", [(0, "#e8472f"), (.5, "#ff9a4d"), (1, "#d23a2c")])
    b += specks(19, 70, 0, 500)
    rnd = random.Random(20)
    for y0, k, o in ((60, .55, .55), (120, .8, .8), (230, 1.2, 1)):
        b += f'<path d="M0 {y0} Q800 {y0 + 190 * k:.0f} {W} {y0}" fill="none" stroke="#0b0615" stroke-width="{3 * k:.1f}"/>'
        n = int(9 / k)
        for i in range(n):
            t = (i + .5) / n
            x, y = t * W, y0 + 190 * k * 2 * t * (1 - t) + 18 * k
            b += (f'<g transform="translate({x:.0f} {y:.0f}) rotate({rnd.uniform(-5, 5):.1f}) scale({k})" opacity="{o}"><circle cy="60" r="150" fill="url(#g)"/><path d="M0 -20V8" stroke="#0b0615" stroke-width="3"/>'
                  '<rect x="-24" y="6" width="48" height="11" rx="3" fill="#1c0b18"/><ellipse cy="62" rx="52" ry="49" fill="url(#l)"/>'
                  '<path d="M-44 38Q0 50 44 38M-52 60Q0 74 52 60M-45 84Q0 98 45 84" fill="none" stroke="#7d1f1d" stroke-width="2.5" opacity=".6"/><rect x="-24" y="106" width="48" height="11" rx="3" fill="#1c0b18"/><path d="M0 117V150" stroke="#fdd04c" stroke-width="5"/></g>')
    b += poly(ridge(22, 930, 90, [(.2, .6, .3), (.8, .7, .3)]), "#160a1c")
    svg("lanterns", d, b)


def dunes():
    d, b = back([(0, "#f3d9b1"), (.5, "#f9e8cb"), (1, "#f0c795")])
    d += "".join(grad(f"d{i}", [(0, a), (1, c)]) for i, (a, c) in enumerate((("#ecc897", "#e2b47c"), ("#e0a96d", "#d0925a"), ("#c98650", "#b06c3d"))))
    b += '<circle cx="1270" cy="260" r="92" fill="#fff6e2"/>'
    b += '<path d="M0 640Q300 520 640 610T1180 560T1600 620V1000H0Z" fill="url(#d0)"/><path d="M0 760Q420 600 820 740T1600 690V1000H0Z" fill="url(#d1)"/><path d="M0 760Q420 600 820 740Q600 760 460 1000H0Z" fill="#fff" opacity=".13"/>'
    b += '<path d="M0 910Q520 860 900 800Q1240 740 1600 880V1000H0Z" fill="url(#d2)"/><path d="M900 800Q1240 740 1600 880V1000H1250Q1180 850 900 800Z" fill="#6d3d25" opacity=".28"/>'
    svg("dunes", d, b)


def winter():
    d, b = back([(0, "#cfe0ec"), (.6, "#eaf2f6"), (1, "#fdfdfb")])
    b += '<circle cx="1300" cy="270" r="84" fill="#fff"/>' + poly(ridge(25, 690, 260, [(.3, .8, .3), (.78, 1, .28)]), "#b9cedc") + poly(ridge(26, 790, 150, [(.1, .7, .3), (.6, .6, .3)]), "#d3e0e8")
    rnd = random.Random(27)
    for base, n, lo, hi, tree in ((830, 34, 60, 110, "#8fabba"), (930, 20, 110, 200, "#54727f")):
        b += f'<path d="M0 {base - 20}Q400 {base - 70} 800 {base - 24}T1600 {base - 40}V1000H0Z" fill="#f4f8fa"/>'
        for i in range(n):
            x, h = (i + rnd.random()) * W / n, rnd.uniform(lo, hi)
            for k in range(3):
                y, w = base - h + k * h * .27, h * (.16 + .09 * k)
                b += f'<path d="M{x:.0f} {y:.0f}l{w:.0f} {h * .42:.0f}h-{2 * w:.0f}z" fill="{tree}"/><path d="M{x:.0f} {y:.0f}l{w * .55:.0f} {h * .23:.0f}q-{w * .5:.0f} -{h * .05:.0f} -{w * 1.1:.0f} 0z" fill="#fff"/>'
    b += '<path d="M0 960Q500 890 900 945T1600 920V1000H0Z" fill="#fff"/>'
    svg("winter", d, b + specks(28, 170, 0, 1000, big=4.5, lo=.5, hi=1))


def galaxy():
    d, b = back([(0, "#05060f"), (1, "#0d0a24")])
    d += "".join(f'<radialGradient id="n{i}"><stop offset="0" stop-color="{c}" stop-opacity="{o}"/><stop offset="1" stop-color="{c}" stop-opacity="0"/></radialGradient>' for i, (c, o) in enumerate((("#6a4bd8", .55), ("#d8569a", .4), ("#3f8fe0", .45), ("#ffe2b0", .55))))
    b += '<g transform="rotate(-28 1050 480)">' + "".join(f'<ellipse cx="{x}" cy="{y}" rx="{rx}" ry="{ry}" fill="url(#n{i})"/>' for x, y, rx, ry, i in ((700, 500, 800, 210, 0), (1300, 440, 700, 180, 2), (1000, 520, 520, 130, 1), (1100, 480, 420, 70, 3)))
    rnd = random.Random(30)
    b += "".join(f'<circle cx="{rnd.uniform(-200, 2100):.0f}" cy="{rnd.gauss(480, 95):.0f}" r="{rnd.uniform(.5, 1.6):.1f}" fill="#fff" opacity="{rnd.uniform(.3, .95):.2f}"/>' for _ in range(420)) + "</g>" + specks(31, 200, 0, 1000)
    for x, y, r in ((1330, 210, 15), (380, 300, 10), (820, 130, 8), (1480, 720, 11)):
        b += f'<path d="M{x} {y - r * 2}Q{x} {y} {x + r * 2} {y}Q{x} {y} {x} {y + r * 2}Q{x} {y} {x - r * 2} {y}Q{x} {y} {x} {y - r * 2}Z" fill="#fff"/>'
    svg("galaxy", d, b)


def koi():
    d, b = back([(0, "#0f4a5c"), (1, "#062330")])
    rnd = random.Random(33)
    for x, y in ((1220, 420), (420, 760), (700, 180)):
        b += "".join(f'<ellipse cx="{x}" cy="{y}" rx="{r}" ry="{r * .8:.0f}" fill="none" stroke="#9fe3e6" stroke-width="2" opacity="{.3 - r / 1600:.2f}"/>' for r in range(70, 440, 62))
    def fish(x, y, turn, k, body, spots):
        g = f'<g transform="translate({x} {y}) rotate({turn}) scale({k})"><g opacity=".25" transform="translate(16 26)"><path d="M-130 0C-70 -48 70 -52 130 0C70 52 -70 48 -130 0Z" fill="#001018"/></g>'
        g += f'<path d="M-112 0C-160 -20 -196 -62 -214 -50C-204 -22 -196 -10 -172 2C-200 16 -212 34 -206 58C-184 58 -150 20 -112 0Z" fill="{body}" opacity=".8"/><path d="M40 -36C30 -80 -6 -96 -22 -90C-16 -66 -8 -48 4 -36ZM40 36C30 80 -6 96 -22 90C-16 66 -8 48 4 36Z" fill="{body}" opacity=".7"/>'
        g += f'<path d="M-130 0C-70 -48 70 -52 130 0C70 52 -70 48 -130 0Z" fill="{body}"/>' + "".join(f'<ellipse cx="{a}" cy="{c}" rx="{r}" ry="{r * .7:.0f}" fill="{f}"/>' for a, c, r, f in spots)
        return g + '<circle cx="98" cy="-15" r="4.5" fill="#10141c"/><circle cx="98" cy="15" r="4.5" fill="#10141c"/></g>'
    b += fish(1230, 410, -35, 1.25, "#fdf6ec", ((60, -8, 34, "#e8492e"), (-20, 10, 36, "#e8492e"), (-84, -4, 18, "#20242e")))
    b += fish(940, 700, 160, 1.05, "#f7a13c", ((30, 6, 26, "#ffd08a"), (-50, -6, 22, "#fff1d8"))) + fish(1430, 760, 215, .8, "#fdf6ec", ((20, 0, 40, "#20242e"),)) + fish(420, 380, 25, .85, "#e8492e", ((-30, 0, 26, "#fdf6ec"),))
    for x, y, r in ((150, 160, 120), (330, 90, 80), (1520, 130, 110), (120, 900, 150), (640, 930, 90), (1530, 950, 90)):
        a = rnd.uniform(0, 6.28)
        b += f'<path d="M{x} {y}L{x + r * math.cos(a):.0f} {y + r * math.sin(a):.0f}A{r} {r} 0 1 1 {x + r * math.cos(a - .5):.0f} {y + r * math.sin(a - .5):.0f}Z" fill="#2f7d5b"/><circle cx="{x}" cy="{y}" r="{r * .6:.0f}" fill="none" stroke="#56a878" stroke-width="2" opacity=".5"/>'
    svg("koi", d, b)


def momiji():
    d, b = back([(0, "#2a1420"), (.6, "#5e2430"), (1, "#a8492f")])
    b += '<circle cx="1240" cy="330" r="150" fill="#f6c98a" opacity=".9"/>' + cloud(900, 420, 620, "#f1c9a0", .3, 3, 5) + cloud(140, 620, 560, "#f1c9a0", .2, 3, 6)
    leaf = "M0 40"
    tips = [(-150, 40), (-112, 74), (-70, 88), (-35, 98), (0, 108), (35, 98), (70, 88), (112, 74), (150, 40)][1:-1]
    leaf = "M0 22"
    for i, (a, r) in enumerate(tips):
        q, m = math.radians(a), math.radians(a + 17)
        leaf += f"L{r * math.sin(q):.0f} {-r * math.cos(q):.0f}" + (f"L{34 * math.sin(m):.0f} {-34 * math.cos(m):.0f}" if i < len(tips) - 1 else "")
    d += f'<g id="m"><path d="{leaf}Z" stroke-linejoin="round" stroke-width="5"/><path d="M0 10V74" fill="none" stroke-width="5" stroke-linecap="round"/></g>'
    b += '<g stroke="#1b0c14" fill="none" stroke-linecap="round"><path d="M1640 60C1400 90 1240 60 1020 150" stroke-width="20"/><path d="M1330 80C1260 150 1220 190 1130 220M1500 70C1470 170 1420 210 1380 270" stroke-width="10"/></g>'
    rnd = random.Random(36)
    spots = [(rnd.uniform(1000, 1600), rnd.uniform(20, 270), rnd.uniform(.5, .95)) for _ in range(34)] + [(rnd.uniform(0, 1600), rnd.uniform(250, 980), rnd.uniform(.3, .8)) for _ in range(30)]
    for x, y, k in spots:
        c = rnd.choice(("#e4572e", "#f08a35", "#c93a2b", "#f6b042"))
        b += f'<use href="#m" transform="translate({x:.0f} {y:.0f}) rotate({rnd.uniform(0, 360):.0f}) scale({k:.2f})" fill="{c}" stroke="{c}"/>'
    svg("momiji", d, b)


for draw in (torii, neon, aurora, seigaiha, bamboo, lanterns, dunes, winter, galaxy, koi, momiji): draw()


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
