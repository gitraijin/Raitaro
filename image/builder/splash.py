"""Boot splash: 雷太郎 on black. The firmware shows it before Linux starts."""
import sys
from PIL import Image, ImageDraw, ImageFont
W, H = 640, 300
img = Image.new("RGB", (W, H), "#000000")
d = ImageDraw.Draw(img)
def line(text, size, y, colour, font, spacing=0):
    f = ImageFont.truetype(f"/usr/share/fonts/opentype/noto/{font}", size, index=0)
    width = sum(d.textlength(c, f) for c in text) + spacing * (len(text) - 1)
    x = (W - width) / 2
    for c in text:
        d.text((x, y), c, font=f, fill=colour)
        x += d.textlength(c, f) + spacing
line("雷太郎", 130, 10, "#fdd04c", "NotoSansCJK-Bold.ttc", 10)
line("RAITARO", 34, 215, "#f7931a", "NotoSansCJK-Regular.ttc", 18)
img.save(sys.argv[1], "BMP")
