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

    def test_installer_persistent_storage(self):
        script = (ROOT / "install.sh").read_text(encoding="utf8").rsplit('install_net_merge "$@"', 1)[0]
        overlay = "overlayfs:/overlay / overlay rw,lowerdir=/,upperdir=/overlay/upper,workdir=/overlay/work 0 0\n"
        disk = "/dev/fitrw /overlay f2fs rw,relatime 0 0\n"
        with TemporaryDirectory() as tmp:
            mounts = Path(tmp) / "mounts"
            for table, result in [
                ("/dev/root / ext4 rw 0 0\n", "/"), (disk+overlay, "/overlay"),
                ("tmpfs / tmpfs rw 0 0\n", ""), (overlay, ""),
                (disk+overlay.replace("rw,", "ro,"), ""),
                (disk.replace("f2fs", "tmpfs")+overlay, ""),
                (disk+overlay+"tmpfs /overlay/upper/tmp tmpfs rw 0 0\n", ""),
            ]:
                mounts.write_text(table)
                p = subprocess.run(["sh", "-c", script+'\npersistent_store "$1"', "_", str(mounts)],
                                   text=True, capture_output=True)
                self.assertEqual(p.returncode == 0, bool(result))
                self.assertEqual(p.stdout.strip(), result)

    def test_loop_backing_requires_real_disk_identity(self):
        script = (ROOT / "install.sh").read_text(encoding="utf8").rsplit('install_net_merge "$@"', 1)[0]
        overlay = "overlayfs:/overlay / overlay rw,lowerdir=/,upperdir=/overlay/upper,workdir=/overlay/work 0 0\n"
        disk = "/dev/loop7 /overlay ext4 rw,relatime 0 0\n"
        with TemporaryDirectory() as tmp:
            mounts = Path(tmp) / "mounts"
            mounts.write_text(disk+overlay)
            # Only the device/sysfs I/O is substituted; exercise the real
            # persistence decision via persistent_store.
            h = r'''
block_kernel_name() {
    case "$1" in /dev/loop7) printf '%s\n' "$LOOP_ID" ;; *) printf '%s\n' "$KERNEL";; esac
}
cat() {
    [ "$1" = /sys/class/block/loop7/loop/backing_file ] || return 1
    printf '%s\n' "$BACKING"
}
persistent_store "$1"
'''
            for path, kernel, loop_id, ok in [
                ("/dev/root", "sda2", "loop7", True),
                ("/dev/mmcblk0p4", "mmcblk0p4", "loop7", True),
                ("/dev/nvme0n1p2", "nvme0n1p2", "loop7", True),
                ("/dev/root", "ram0", "loop7", False),
                ("/dev/root", "zram0", "loop7", False),
                ("/dev/root", "dm-0", "loop7", False),
                ("/dev/root", "sda2", "loop8", False),
                ("/tmp/disk.img", "sda2", "loop7", False),
                ("/dev/root (deleted)", "sda2", "loop7", False),
                ("/dev/shm/image", "sda2", "loop7", False),
                ("/dev/root", "", "loop7", False),
            ]:
                p = subprocess.run(["sh","-c",script+h,"_",str(mounts)], capture_output=True,
                    env={**os.environ,"BACKING":path,"KERNEL":kernel,"LOOP_ID":loop_id})
                self.assertEqual(p.returncode == 0,ok,(path,kernel,p.stderr))
