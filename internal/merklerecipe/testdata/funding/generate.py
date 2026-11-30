#!/usr/bin/env python3
"""Compile Fixture.sol with forge and write each contract's creation bytecode to artifacts.json."""
import json
import pathlib
import shutil
import subprocess
import tempfile

here = pathlib.Path(__file__).resolve().parent
with tempfile.TemporaryDirectory() as root:
    source = pathlib.Path(root, "src")
    source.mkdir()
    shutil.copy(here / "Fixture.sol", source)
    pathlib.Path(root, "foundry.toml").write_text(
        '[profile.default]\nsrc = "src"\nout = "out"\nsolc = "0.8.28"\noptimizer = true\nbytecode_hash = "none"\ncbor_metadata = false\n'
    )
    subprocess.run(["forge", "build", "--root", root], check=True)
    artifacts = {
        path.stem: json.loads(path.read_text())["bytecode"]["object"]
        for path in sorted(pathlib.Path(root, "out", "Fixture.sol").glob("*.json"))
    }
(here / "artifacts.json").write_text(json.dumps(artifacts, indent=2) + "\n")
