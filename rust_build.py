"""Build the Zed extension regardless of whether a Rust toolchain is installed."""

import hashlib
import os
import platform
from pathlib import Path
import shutil
import subprocess


TARGET = 'wasm32-wasip2'


def installed_cargo():
    user_bin = Path.home() / '.cargo' / 'bin'
    search_path = os.pathsep.join((os.environ.get('PATH', ''), str(user_bin)))
    cargo = shutil.which('cargo', path=search_path)
    rustc = shutil.which('rustc', path=search_path)
    if cargo is None or rustc is None:
        return None
    result = subprocess.run([rustc, '--print', 'target-libdir', '--target', TARGET],
                            capture_output=True, text=True)
    if result.returncode == 0 and any(Path(result.stdout.strip()).glob('libstd-*.rlib')):
        return cargo
    return None


def temporary_cargo(workdir, env):
    machine = {'arm64': 'aarch64', 'x86_64': 'x86_64'}.get(platform.machine())
    if platform.system() != 'Darwin' or machine is None:
        raise RuntimeError(f'Install Rust with the {TARGET} target to compile the Zed extension.')
    url = f'https://static.rust-lang.org/rustup/dist/{machine}-apple-darwin/rustup-init'
    rustup = workdir / 'rustup-init'
    checksum = workdir / 'rustup-init.sha256'
    print('Downloading a temporary Rust toolchain to compile the extension…', flush=True)
    for suffix, destination in (('', rustup), ('.sha256', checksum)):
        subprocess.run(['/usr/bin/curl', '--fail', '--location', '--silent', '--show-error',
                        '--connect-timeout', '15', '--output', destination, url + suffix], check=True)
    digest = hashlib.sha256(rustup.read_bytes()).hexdigest()
    expected_checksum = checksum.read_text().split()
    if not expected_checksum or expected_checksum[0] != digest:
        raise RuntimeError('The Rust installer checksum did not match.')
    rustup.chmod(0o700)
    cargo_bin = workdir / 'cargo' / 'bin'
    env.pop('RUSTUP_TOOLCHAIN', None)
    env.update(CARGO_HOME=str(cargo_bin.parent), RUSTUP_HOME=str(workdir / 'rustup'))
    subprocess.run([rustup, '-y', '--no-modify-path', '--profile', 'minimal',
                    '--default-toolchain', 'stable', '--target', TARGET], env=env, check=True)
    return cargo_bin / 'cargo'


def build_extension(source, workdir):
    env = os.environ.copy()
    cargo = installed_cargo() or temporary_cargo(workdir, env)
    env['PATH'] = os.pathsep.join((str(Path(cargo).parent), env.get('PATH', '')))
    env['RUSTC_WRAPPER'] = ''
    project = workdir / 'extension'
    shutil.copytree(source, project)
    target_dir = workdir / 'target'
    subprocess.run([cargo, 'build', '--release', '--target', TARGET, '--target-dir', target_dir],
                   cwd=project, env=env, check=True)
    wasm = target_dir / TARGET / 'release' / 'go_package_on_open.wasm'
    with wasm.open('rb') as binary:
        if binary.read(8) != b'\x00asm\x0d\x00\x01\x00':
            raise RuntimeError('The extension build did not produce a WebAssembly component.')
    return wasm
