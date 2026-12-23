import os
from pathlib import Path
import subprocess
from tempfile import TemporaryDirectory
import unittest

from release_gate import BUDGET, ROOT, bootstrap, delta, payload


class PackageRelease(unittest.TestCase):
    def test_payload_and_budget(self):
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "hello").write_bytes(b"12345")
            os.symlink("hello", root / "sym")
            (root / "empty").mkdir()
            self.assertEqual(payload(root), 10)
        for sign in (-1,1):
            for amount, ok in ((BUDGET,True),(BUDGET+1,False)):
                d = delta({"a":{"bytes":3_000_000}},{"a":{"bytes":3_000_000+amount*sign}})
                self.assertEqual(abs(d)<=BUDGET,ok)

    def test_bootstrap_rejects_test_key(self):
        with TemporaryDirectory() as tmp:
            key = Path(tmp) / "key"
            key.write_bytes(b"not the official public key")
            with self.assertRaisesRegex(ValueError,"distribution key"):
                bootstrap({},Path(tmp),key)

    def test_install_target(self):
        s = (ROOT / "install.sh").read_text().rsplit('install_net_merge "$@"',1)[0]
        with TemporaryDirectory() as tmp:
            arch, release = [Path(tmp)/x for x in ("arch","release")]
            for cpu,target,ok in [
                ("aarch64_cortex-a53", "'qualcommax/ipq807x'",True),
                ("aarch64_cortex-a53", '"qualcommax/ipq807x"',True),
                ("aarch64_cortex-a53", "qualcommax/ipq807x",True),
                ("aarch64_cortex-a53", "mediatek/filogic",False),
                ("x86_64", "qualcommax/ipq807x",False),
            ]:
                arch.write_text(cpu+"\n")
                release.write_text("DISTRIB_TARGET="+target+"\n")
                result=subprocess.run(["sh","-c",s+'\nplatform_ok "$1" "$2"',"_",str(arch),str(release)])
                self.assertEqual(result.returncode==0,ok)
