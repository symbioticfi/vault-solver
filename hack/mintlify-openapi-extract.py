#!/usr/bin/env python3
"""Extract the single inline OpenAPI document from Mintlify endpoint markdown."""

import re
import sys

blocks = re.findall(r"^````yaml [a-z]+ /[^\n]+\n(openapi:[\s\S]*?)^````$", sys.stdin.read(), re.MULTILINE)
if len(blocks) != 1:
    sys.exit(f"expected one OpenAPI document, found {len(blocks)}")
sys.stdout.write(re.sub(r"(?:^[ \t]*\n)+\Z", "", blocks[0], flags=re.MULTILINE))
