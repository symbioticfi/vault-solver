#!/usr/bin/env python3
"""Download the full OpenAPI attachment linked from KyberSwap's EVM swaps docs."""

from html.parser import HTMLParser
import pathlib
import re
import subprocess
import sys
from urllib.parse import unquote, urlsplit


class OpenAPIAttachment(HTMLParser):
    def __init__(self):
        super().__init__()
        self.links = set()

    def handle_starttag(self, tag, attrs):
        if tag != "a":
            return
        href = dict(attrs).get("href") or ""
        target = urlsplit(href)
        filename = pathlib.PurePosixPath(unquote(target.path)).name
        if (
            target.scheme == "https"
            and re.fullmatch(r"[0-9]+-files\.gitbook\.io", target.netloc)
            and re.fullmatch(r"KyberSwapAggregator_EVMAPIs_[\w.-]+\.yaml", filename)
        ):
            self.links.add(href)


parser = OpenAPIAttachment()
parser.feed(sys.stdin.read())
if len(parser.links) != 1:
    sys.exit(f"expected one KyberSwap EVM OpenAPI attachment, found {len(parser.links)}")

(link,) = parser.links
try:
    attachment = subprocess.check_output(
        ["curl", "-fsSL", "--max-time", "75", "--proto", "=https", "--proto-redir", "=https", link],
        stderr=subprocess.PIPE,
    )
except subprocess.CalledProcessError as err:
    sys.exit(f"KyberSwap EVM OpenAPI attachment download failed (curl exit {err.returncode})")
if not attachment.startswith(b"openapi:"):
    sys.exit("KyberSwap EVM OpenAPI attachment does not start with an OpenAPI version")
# The published YAML has trailing horizontal whitespace on description lines.
sys.stdout.buffer.write(re.sub(rb"[ \t]+(?=\r?$)", b"", attachment, flags=re.MULTILINE))
