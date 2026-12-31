#!/usr/bin/env python3
# SPDX-License-Identifier: GPL-3.0-or-later

"""Python 3.10+ entry point for the isolated infrastructure lanes."""
import sys
from pathlib import Path

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "tests" / "infra"))
from harness import main  # noqa: E402

if __name__ == "__main__":
    sys.exit(main())
