#!/usr/bin/env python3
# VICETK 幻彩叠影（ETK 单图1）渲染入口。
# 调用 ETK 原版 style_single_1.create_style_single_1，输出 PNG 到 stdout。
# 用法：python3 render.py <poster_path> <zh> <en>
import sys
import base64
import random

# 固定随机种子：示意海报/缩略图每次稳定（原版 random.shuffle 否则每次色不同）
random.seed(20261201)

from style_single_1 import create_style_single_1


def main():
    if len(sys.argv) < 3:
        sys.exit(1)
    poster_path = sys.argv[1]
    zh = sys.argv[2]
    en = sys.argv[3] if len(sys.argv) > 3 else ''
    zh_font = '/app/kaleido/fonts/zh_font.ttf'
    en_font = '/app/kaleido/fonts/en_font.ttf'
    result = create_style_single_1(
        poster_path,
        (zh, en),
        (zh_font, en_font),
        font_size=(1.0, 1.0),
        blur_size=50,
        color_ratio=0.8,
        item_count=None,
        config={},
    )
    if not result:
        sys.exit(1)
    sys.stdout.buffer.write(base64.b64decode(result))


if __name__ == '__main__':
    main()
