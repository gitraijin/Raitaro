#!/usr/bin/env python3
"""The small world map of the Bitcoin window and the countries of the addresses.

  python3 -I webdev/geo.py DIR     (DIR gets the downloads)

Sources, both without conditions: Natural Earth (public domain) for the map,
iptoasn.com by way of @ip-location-db/iptoasn-country (PDDL) for the addresses.
The node looks an address up by itself; nobody is asked where a peer is.
"""
import csv, gzip, hashlib, io, ipaddress, json, os, struct, sys, tarfile, urllib.request

HERE = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
NE = 'https://raw.githubusercontent.com/nvkelso/natural-earth-vector/v5.1.2/geojson/'
FILES = {
    'land.json': (NE + 'ne_110m_land.geojson', '9e0729ee253ca7d7a5c4ae9395fb1902264c5377c52e224d13dd85010e2835d9'),
    'countries.json': (NE + 'ne_50m_admin_0_countries.geojson', '3e458fc036ad0a66411f2c1e6cac49c5d7bfb81cb1123bc513b22511a2b7fdeb'),
    'ip.tgz': ('https://registry.npmjs.org/@ip-location-db/iptoasn-country/-/iptoasn-country-2.3.2026061719.tgz', '4241634a0aad79f900be0bc11c1957ab5789ad4ca1f0dd89659205699869f51b'),
}
W, H, TOP, BOTTOM = 360, 134, 78, -56  # one unit is one degree
STEP = 3


def get(folder, name):
    url, want = FILES[name]
    path = os.path.join(folder, name)
    if not os.path.exists(path):
        with urllib.request.urlopen(url) as r, open(path, 'wb') as f:
            f.write(r.read())
    data = open(path, 'rb').read()
    if hashlib.sha256(data).hexdigest() != want:
        sys.exit(f'{name}: another checksum: {hashlib.sha256(data).hexdigest()}')
    return data


def inside(x, y, rings):
    odd = False
    for ring in rings:
        for (x1, y1), (x2, y2) in zip(ring, ring[1:]):
            if (y1 > y) != (y2 > y) and x < (x2 - x1) * (y - y1) / (y2 - y1) + x1:
                odd = not odd
    return odd


def world(land, countries):
    shapes = []
    for f in land['features']:
        g = f['geometry']
        for poly in [g['coordinates']] if g['type'] == 'Polygon' else g['coordinates']:
            rings = [[p[:2] for p in r] for r in poly]
            xs, ys = [p[0] for p in rings[0]], [p[1] for p in rings[0]]
            shapes.append((min(xs), max(xs), min(ys), max(ys), rings))
    path, row = [], 0
    for i in range(H // STEP):
        y, last = i * STEP + STEP / 2, None
        for j in range(W // STEP):
            x = j * STEP + STEP / 2 + (STEP / 2 if i % 2 else 0)
            lon, lat = x - 180, TOP - y
            if any(a <= lon <= b and c <= lat <= d and inside(lon, lat, r) for a, b, c, d, r in shapes):
                path.append(f'M{x:g} {y:g}h0')
    at = {}
    for f in countries['features']:
        p = f['properties']
        cc = p['ISO_A2_EH'] if len(p['ISO_A2_EH']) == 2 else p['ISO_A2']
        if len(cc) == 2 and cc != '-9' and cc not in at:
            at[cc] = [round(p['LABEL_X'] + 180), round(min(max(TOP - p['LABEL_Y'], 2), H - 2))]
    return ''.join(path), dict(sorted(at.items()))


def ranges(tgz, version):
    with tarfile.open(fileobj=io.BytesIO(tgz)) as t:
        text = t.extractfile(f'package/iptoasn-country-{version}.csv').read().decode()
    out, end = [], -1  # (first address, country); a gap nobody uses belongs to the one before
    for a, b, cc in csv.reader(io.StringIO(text)):
        a, b = (int(ipaddress.ip_address(x)) if not x.isdigit() else int(x) for x in (a, b))
        if version == 'ipv6':  # nets smaller than a /48 do not matter here
            a, b = a >> 80, b >> 80
        if a <= end:
            a = end + 1
        if a > b or len(cc) != 2:
            continue
        if not out or out[-1][1] != cc:
            out.append((a, cc))
        end = b
    return out


def main():
    folder = sys.argv[1]
    path, at = world(json.loads(get(folder, 'land.json')), json.loads(get(folder, 'countries.json')))
    with open(HERE + '/node/internal/server/web/world.js', 'w') as f:
        f.write("'use strict'\n// Made by webdev/geo.py from Natural Earth (public domain): the land as dots, one place for each country.\n"
                f"const WORLD = {{ w: {W}, h: {H}, land: '{path}',\n  at: {json.dumps(at, separators=(',', ':'))} }}\n")
    tgz, raw = get(folder, 'ip.tgz'), io.BytesIO()
    for version, form in (('ipv4', '>I'), ('ipv6', '>Q')):
        rows = [r for r in ranges(tgz, version) if version == 'ipv6' or r[0] < 1 << 32]
        raw.write(struct.pack('>I', len(rows)))
        for a, _ in rows:  # first all addresses, then all countries: that packs better
            raw.write(struct.pack('>I', a) if version == 'ipv4' else struct.pack('>Q', a)[2:])
        for _, cc in rows:
            raw.write((cc or '--').encode())
        print(version, len(rows))
    out = gzip.compress(raw.getvalue(), 9, mtime=0)
    with open(HERE + '/node/internal/node/geo.bin.gz', 'wb') as f:
        f.write(out)
    print(len(path), 'map,', len(at), 'countries,', len(out), 'bytes of addresses')


main()
