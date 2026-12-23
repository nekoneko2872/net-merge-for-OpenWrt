"""Offline black-box tests for the BusyBox-compatible install.sh entry point.

Run: python3 -m unittest discover -s openwrt/lab -p test_install_portable.py
No root, network, package manager, or router is required. The sandbox only maps
the OS metadata paths. The release key pin, shell and transaction logic are real;
wget/jsonfilter/apk are fixture commands, not a substitute for a router test.
"""
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[2]
API = 'https://api.github.com/repos/nekoneko2872/net-merge-for-OpenWrt/releases'
KEY = b"""-----BEGIN PUBLIC KEY-----
MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAEIvBb7Jnjxnqa8L4XkdgWskcAuYEY
nnfGf9DQpjLIHM2kUy3mGB3WqzCkwCY2oC31rK+u4QnJR3zN73x8zzp6Og==
-----END PUBLIC KEY-----
"""
PKGS = ['luci-app-net-merge', 'luci-i18n-net-merge-ja', 'net-merge']
FAKE = r'''#!/usr/bin/env python3
import json, os, re, shutil, sys
from pathlib import Path
d=Path(os.environ['FIXTURE'])
cfg=json.loads((d/'state').read_text())
args=sys.argv[1:]; tool=Path(sys.argv[0]).name
# Asset fetches run under a small ulimit -f; keep the per-request log very small.
if tool=='wget':
    with (d/'requests').open('a') as f:
        f.write('A' if '/assets/' in args[-1] else 'D' if '/download/' in args[-1] else 'M')
if tool!='wget' or ('/assets/' not in args[-1] and '/download/' not in args[-1]):
    with (d/'log').open('a') as f: print(json.dumps([tool]+args), file=f)
if tool=='id':
    print('0')
elif tool=='jsonfilter':
    doc=json.loads(Path(args[args.index('-i')+1]).read_bytes())
    e=args[args.index('-e')+1]
    if e=='@.assets[*].name':
        for row in doc['assets']: print(row['name'])
    elif e.startswith('@.assets['):
        m=re.fullmatch(r'@\.assets\[@\.name="([^"]+)"\]\.(url|size|digest)',e)
        assert m
        rows=[a[m[2]] for a in doc['assets'] if a['name']==m[1]]
        if not rows: sys.exit(1)
        for v in rows: print(v)
    elif e.startswith('@.info'):
        print(doc['info'][e[7:] if e.startswith('@.info.') else e[8:-2]])
    else:
        v=doc[e[2:]];print(json.dumps(v) if type(v) is bool else v)
elif tool=='wget':
    url=args[-1]; out=args[args.index('-O')+1]
    if '/download/' in url:
        assert url.startswith('https://github.com/nekoneko2872/net-merge-for-OpenWrt/releases/download/'+cfg['tag']+'/')
        if cfg.get('direct_blocked'):
            Path(out).write_bytes(b'partial')
            sys.exit(1)
        name=url.split('/')[-1]
        if cfg.get('bad_direct') and name=='net-merge-public.pem':
            Path(out).write_bytes(b'x'*178);sys.exit(0)
        entry=next(a for a in json.loads((d/'metadata').read_text())['assets'] if a['name']==name)
        shutil.copy(d/'assets'/entry['url'].split('/')[-1],out)
    elif '/assets/' in url:
        assert '--header=Accept: application/octet-stream' in args
        shutil.copy(d/'assets'/url.rsplit('/',1)[1],out)
    else:
        assert url==cfg['api']+'/latest' or url==cfg['api']+'/tags/'+cfg['tag']
        shutil.copy(d/'metadata',out)
elif tool=='apk':
    if args==['--version']:
        print('apk-tools 3.0.5-r1, compiled for x86_64.'); sys.exit(0)
    assert args[:4]==['--repositories-file','/dev/null','--no-network','--no-cache']
    assert args[4]=='--keys-dir' and (Path(args[5])/'net-merge-public.pem').is_file()
    args=args[6:]
    if args[0]=='verify':
        assert len(args)==4
        sys.exit(1 if cfg.get('bad_signature') else 0)
    if args[0]=='adbdump':
        assert args[1:3]==['--format','json']
        print(Path(args[3]).read_text()); sys.exit(0)
    if args[0]=='add':
        assert '--force-non-repository' in args
        paths=[Path(x) for x in args if x.startswith('./')]
        assert len(paths)==3
        if '--simulate' in args:
            if cfg.get('missing'): print('ERROR: unable to select packages'); sys.exit(1)
            for i, path in enumerate(paths):
                info=json.loads(path.read_text())['info']
                print('(%s/3) Installing %s (%s)'%(i+1,info['name'],info['version']))
            if cfg.get('extra'): print('(4/4) Purging unrelated (1.0-r1)')
            print('OK: 0 MiB in 3 packages')
        else:
            (d/'committed').write_text('ok')
        sys.exit(0)
    if args[0]=='info':
        sys.exit(0 if (d/'committed').exists() else 1)
    sys.exit(8)
'''


@unittest.skipUnless(os.name == 'posix' and shutil.which('sh'), 'requires POSIX sh')
class InstallerTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.d = Path(self.tmp.name)
        self.bin = self.d / 'bin'
        self.bin.mkdir()
        (self.d/'assets').mkdir()
        for cmd in ('id', 'apk', 'wget', 'jsonfilter'):
            p = self.bin / cmd
            p.write_text(FAKE)
            p.chmod(0o755)
        self.sh = self.d / 'install.sh'
        script = (ROOT / 'install.sh').read_text()
        for path, name in [('/etc/openwrt_release', 'release'), ('/etc/apk/arch', 'arch'), ('/proc/mounts', 'mounts')]:
            script = script.replace(path, str(self.d/name))
        self.sh.write_text(script)
        (self.d/'mounts').write_text('/dev/sda2 / ext4 rw,relatime 0 0\n')
        self.make_bundle()

    def make_bundle(self, *, arch='x86_64', target='x86/64', legacy=False, tag='v1.2.4', wrong_arch=False):
        (self.d/'arch').write_text(arch+'\n')
        (self.d/'release').write_text("DISTRIB_ID='OpenWrt'\nDISTRIB_TARGET='%s'\n"%target)
        self.cfg = {'api': API, 'tag': tag}
        self.ver = tag[1:]+'-r2'
        data = {}
        for name in PKGS:
            core = name=='net-merge'
            file = name+'-'+self.ver+('_'+arch if core and not legacy else '')+'.apk'
            data[file] = json.dumps({'info': {'name':name, 'version':self.ver,
                'arch': ('oops' if wrong_arch else arch) if core else 'noarch',
                'installed-size':5460}}).encode()
        data['net-merge-public.pem'] = KEY
        manifest = ''.join(hashlib.sha256(b).hexdigest()+'  '+n+'\n' for n,b in data.items()).encode()
        data['SHA256SUMS'+('' if legacy else '.'+arch)] = manifest
        self.metadata = {'tag_name':tag, 'draft':False, 'prerelease':False, 'assets':[]}
        for i,(n,b) in enumerate(data.items(),1):
            self.metadata['assets'].append({'size':len(b),'name':n,'url':f'{API}/assets/{i}',
                'digest':'sha256:'+hashlib.sha256(b).hexdigest()})
            (self.d/'assets'/str(i)).write_bytes(b)

    def run_script(self, *args, ok=False, answer="", tty=False):
        (self.d/'state').write_text(json.dumps(self.cfg))
        (self.d/'metadata').write_text(json.dumps(self.metadata))
        env={**os.environ,'FIXTURE':str(self.d),'PATH':str(self.bin)+':'+os.environ['PATH']}
        call=['sh',str(self.sh),*args]
        if tty:
            import pty
            master,slave=pty.openpty()
            try:
                os.write(master,answer.encode())
                res=subprocess.run(call,text=True,encoding='utf8',capture_output=True,stdin=slave,env=env,timeout=30)
            finally:
                os.close(master)
                os.close(slave)
        else:
            res=subprocess.run(call,text=True,encoding='utf8',capture_output=True,input=answer,env=env,timeout=30)
        if ok: self.assertEqual(res.returncode,0,res.stdout+res.stderr)
        else:
            self.assertNotEqual(res.returncode,0,res.stdout+res.stderr)
            self.assertFalse((self.d/'committed').exists())
        return res

    def test_latest_check_and_commit(self):
        self.run_script('--check',ok=True)
        self.assertFalse((self.d/'committed').exists())
        self.assertIn(API+'/latest',(self.d/'log').read_text())
        self.run_script(ok=True)
        self.assertTrue((self.d/'committed').exists())

    def test_explicit_legacy_without_installer(self):
        self.make_bundle(arch='aarch64_cortex-a53',target='qualcommax/ipq807x',legacy=True,tag='v0.1.4')
        self.run_script('--version','v0.1.4','--check',ok=True)
        self.assertIn(API+'/tags/v0.1.4',(self.d/'log').read_text())

    def test_other_legacy_target_not_compatible(self):
        self.make_bundle(arch='aarch64_cortex-a53',target='mediatek/filogic',legacy=True)
        self.run_script('--check')

    def test_other_a53_target_modern_ok(self):
        self.make_bundle(arch='aarch64_cortex-a53',target='mediatek/filogic')
        self.run_script('--check',ok=True)

    def test_mixed_core_revisions_rejected(self):
        a=self.metadata['assets'][2]
        self.metadata['assets'].append(dict(a,name=a['name'].replace('-r2','-r3')))
        self.run_script('--check')

    def test_partial_modern_bundle_never_uses_legacy(self):
        self.make_bundle(arch='aarch64_cortex-a53',target='qualcommax/ipq807x',legacy=True)
        a=self.metadata['assets'][2]
        self.metadata['assets'].append(dict(a,name=a['name'].replace('-r2.apk','-r3_aarch64_cortex-a53.apk')))
        self.run_script('--check')

    def test_bad_tag(self):
        self.run_script('--version','../../latest')
        self.assertFalse((self.d/'log').exists())

    def test_prerelease(self):
        self.metadata['prerelease']=True
        self.run_script('--check')

    def test_missing_signature(self):
        self.cfg['bad_signature']=True
        self.run_script()

    def test_foreign_key(self):
        self.metadata['assets'][3]['digest']='sha256:'+'0'*64
        self.run_script()

    def test_wrong_signed_arch(self):
        self.make_bundle(wrong_arch=True)
        self.run_script()

    def test_bad_manifest_even_with_matching_api_digest(self):
        a=self.metadata['assets'][-1]
        f=self.d/'assets'/a['url'].split('/')[-1]
        b=f.read_bytes().replace(b'luci-app-net-merge',b'evil-app-net-merge')
        f.write_bytes(b); a['digest']='sha256:'+hashlib.sha256(b).hexdigest()
        self.run_script()

    def test_missing_deps(self):
        self.cfg['missing']=True
        self.run_script()

    def test_unrelated_removal(self):
        self.cfg['extra']=True
        self.run_script()

    def test_temp_root_without_network_requests(self):
        (self.d/'mounts').write_text('tmpfs / tmpfs rw 0 0\n')
        self.run_script()
        self.assertNotIn('wget',(self.d/'log').read_text())

    def test_air5_split_overlay(self):
        # Exercise the installer detection itself, substituting only /sys device
        # lookup and the backing directories (the fixture has no block device).
        base=self.d/'overlay'
        dirs=("bin","etc","lib","opt","root","sbin","usr","www")
        for top in ('upper','work'):
            for sub in dirs: (base/top/sub).mkdir(parents=True)
        script=(ROOT/'install.sh').read_text().split('install_net_merge "$@"')[0]
        script=script.replace('for base in /overlay/upper /overlay/work','for base in '+str(base/'upper')+' '+str(base/'work'))
        script=script.replace('[ -d /overlay ] && [ ! -L /overlay ]','[ -d "'+str(base)+'" ] && [ ! -L "'+str(base)+'" ]')
        self.sh.write_text(script+'\nblock_kernel_name() { [ "$1" = /dev/sdb ] && echo sdb; }\npersistent_store "$1"\n')
        m=self.d/'mounts'
        valid="tmpfs / tmpfs rw,relatime 0 0\n/dev/sdb /overlay ext4 rw,noatime 0 0\n"
        valid+=''.join(f'overlayfs:/{d} /{d} overlay rw,noatime,lowerdir=/{d},upperdir=/overlay/upper/{d},workdir=/overlay/work/{d} 0 0\n' for d in dirs)
        for mounts,ok in [(valid,True),(valid.replace(" /usr overlay"," /other overlay"),False),
                (valid.replace("rw,noatime,lowerdir=/etc","ro,noatime,lowerdir=/etc"),False),
                (valid.replace("ext4 rw","ext4 ro"),False), (valid.replace("/dev/sdb","/dev/zram0"),False),
                (valid.replace("upperdir=/overlay/upper/lib","upperdir=/tmp/lib"),False),
                (valid.replace("workdir=/overlay/work/www","workdir=/overlay/work/etc"),False),
                (valid+"tmpfs /overlay/work/bin tmpfs rw 0 0\n",False),
                (valid+"tmpfs /lib/apk tmpfs rw 0 0\n",False)]:
            m.write_text(mounts)
            res=subprocess.run(['sh',str(self.sh),str(m)],capture_output=True,text=True)
            self.assertEqual(res.returncode==0,ok,res.stderr)
            if ok: self.assertEqual(res.stdout.strip(),'/overlay')


    def test_direct_transfers_without_asset_api(self):
        self.run_script('--check',ok=True)
        self.assertEqual((self.d/'requests').read_text(), 'MDDDDD')

    def test_api_fallback_only_one_direct_failure(self):
        self.cfg['direct_blocked']=True
        self.run_script('--check',ok=True)
        self.assertEqual((self.d/'requests').read_text(), 'MDAAAAA')

    def test_digest_failure_does_not_retry(self):
        self.cfg['bad_direct']=True
        self.run_script('--check')
        self.assertEqual((self.d/'requests').read_text(), 'MD')

    def test_confirm_single_bundle(self):
        self.run_script('--confirm',ok=True,answer='y\n',tty=True)
        self.assertEqual((self.d/'requests').read_text(),'MDDDDD')
        self.assertTrue((self.d/'committed').exists())

    def test_confirm_requires_optin(self):
        for answer in ('\n','no\n'):
            self.run_script('--confirm',ok=True,answer=answer,tty=True)
            self.assertFalse((self.d/'committed').exists())
        self.run_script('--confirm',answer='y\n')
        self.run_script('--confirm','--check')
        self.run_script('--check','--confirm')
