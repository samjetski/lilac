# SPDX-License-Identifier: GPL-3.0-or-later

import importlib.util
import os
from pathlib import Path
import sys
import tempfile
import time
import unittest
from unittest.mock import patch


module = Path(__file__).resolve().parents[2] / "internal/targetio/message.py"
spec = importlib.util.spec_from_file_location("doctor_message", module)
doctor = importlib.util.module_from_spec(spec)
spec.loader.exec_module(doctor)


class DoctorMessageTest(unittest.TestCase):
    def test_stalled_client_is_reaped(self):
        with tempfile.TemporaryDirectory() as tmp:
            binary = Path(tmp) / "claude"
            pid = Path(tmp) / "pid"
            binary.write_text(f"#!{sys.executable}\nimport os,time\n"
                              f"with open({str(pid)!r},'w') as stream: stream.write(str(os.getpid()))\n"
                              "time.sleep(60)\n")
            binary.chmod(0o700)
            start = time.monotonic()
            with patch.dict(os.environ, PATH=tmp), patch.object(doctor, "TURN_TIMEOUT", 1):
                with self.assertRaises(TimeoutError):
                    doctor.native_message(dict(client="claude", model="fixture", url="http://127.0.0.1", key="fixture"))
            self.assertLess(time.monotonic()-start, 8)
            with self.assertRaises(ProcessLookupError):
                os.kill(int(pid.read_text()), 0)
