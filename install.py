#!/usr/bin/env python3
"""Install the Zed Go workflow and shell commands using the current user's paths."""

import argparse
from datetime import datetime
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import stat
import platform
import subprocess
import sys
import tarfile
import tempfile

from rust_build import build_extension


HERE = Path(__file__).resolve().parent
TOKEN = re.compile(r'"(?:\\.|[^"\\])*"|//[^\n]*|/\*[\s\S]*?\*/')
DECODER = json.JSONDecoder()
PACKAGE_TEST_TASK = "Go: Test current package"
EXTENSION_ID = 'go-package-on-open'
REPOSITORY = 'https://github.com/unkabas/go-extension-for-zed'
ICON_THEME = 'Go Workbench'
ICON_THEMES = {'workbench': ICON_THEME, 'ascii': 'Go Workbench ASCII'}


def jsonc(text):
    def mask_comments(match):
        value = match[0]
        if value.startswith('"'):
            return value
        return ''.join('\n' if c == '\n' else ' ' for c in value)

    masked = TOKEN.sub(mask_comments, text)
    return re.sub(r'"(?:\\.|[^"\\])*"|,(?=\s*[}\]])',
                  lambda match: ' ' if match[0] == ',' else match[0], masked)


def skip_space(text, start):
    return start + len(text[start:]) - len(text[start:].lstrip())


def insert_items(text, items, depth):
    if not items:
        return text
    masked = jsonc(text)
    opening = skip_space(masked, 0)
    left = opening + 1
    indent = '  ' * (depth + 1)
    lines = ',\n'.join(indent + item.replace('\n', '\n' + indent) for item in items)
    separator = ',' if masked[skip_space(masked, left)] not in '}]' else ''
    tail = text[left:]
    if not tail.startswith('\n'):
        tail = '\n' + '  ' * depth + tail.lstrip(' \t')
    return text[:left] + '\n' + lines + separator + tail


def render(value):
    return json.dumps(value, ensure_ascii=False, indent=2)


def merge_settings(text, defaults, depth=0, *, overwrite=()):
    masked = jsonc(text)
    values = json.loads(masked)
    if not isinstance(values, dict):
        raise ValueError('Expected a JSON object')
    start = skip_space(masked, skip_space(masked, 0) + 1)
    edits = []
    while masked[start] != '}':
        key, end = DECODER.raw_decode(masked, start)
        start = skip_space(masked, skip_space(masked, end) + 1)
        value, end = DECODER.raw_decode(masked, start)
        if key in overwrite and value != defaults[key]:
            edits.append((start, end, render(defaults[key])))
        elif isinstance(value, dict) and isinstance(defaults.get(key), dict):
            edits.append((start, end, merge_settings(text[start:end], defaults[key], depth + 1)))
        elif (key == 'language_servers' and EXTENSION_ID in defaults.get(key, [])
              and isinstance(value, list) and EXTENSION_ID not in value and f'!{EXTENSION_ID}' not in value):
            edits.append((start, end, insert_items(text[start:end], [render(EXTENSION_ID)], depth + 1)))
        start = skip_space(masked, end)
        if masked[start] == ',':
            start = skip_space(masked, start + 1)
    for start, end, new in reversed(edits):
        text = text[:start] + new + text[end:]
    items = [render(key) + ': ' + render(value) for key, value in defaults.items() if key not in values]
    return insert_items(text, items, depth)


def update_array(text, items, is_present):
    existing = json.loads(jsonc(text))
    if not isinstance(existing, list):
        raise ValueError('Expected a JSON array')
    return insert_items(text, [render(item) for item in items if not is_present(existing, item)], 0)


def task(command, label, args, **options):
    return {'label': label, 'command': shlex.quote(str(command)), 'args': args,
            'show_command': False, 'show_summary': False, **options}


def settings(gopls, binary, *, extension_only=False):
    options = {
        'code_lens': 'on',
        'languages': {'Go': {'language_servers': ['gopls', EXTENSION_ID, '...']}},
        'lsp': {
            EXTENSION_ID: {'binary': {'path': str(binary), 'arguments': ['lsp']}},
            'gopls': {'initialization_options': {'newGoFileHeader': False}},
        },
    }
    if gopls is not None:
        options['lsp']['gopls']['binary'] = {'path': str(gopls), 'arguments': ['-mode=stdio']}
    if extension_only:
        return options
    options.update({
        'base_keymap': 'JetBrains',
        'icon_theme': ICON_THEME,
        'buffer_line_height': {'custom': 1.45},
        'project_panel': {'dock': 'left'},
        'terminal': {'dock': 'bottom'},
    })
    options['languages']['Go'].update({
        'format_on_save': 'on',
        'code_actions_on_format': {'source.organizeImports': True},
        'inlay_hints': {'enabled': True},
    })
    options['lsp']['gopls']['initialization_options']['hints'] = {
        'assignVariableTypes': False,
        'compositeLiteralFields': True,
        'compositeLiteralTypes': False,
        'constantValues': False,
        'functionTypeParameters': False,
        'parameterNames': True,
        'rangeVariableTypes': False,
    }
    return options


def update_snippets(text):
    snippets = {
        'Go: Error guard': {
            'prefix': 'goerr',
            'body': ['if err != nil {', '\treturn ${1:err}', '}', '$0'],
        },
        'Go: Test function': {
            'prefix': 'gotestfn',
            'body': ['func Test${1:Name}(t *testing.T) {', '\t$0', '}'],
        },
        'Go: Table-driven test': {
            'prefix': 'gotable',
            'body': ['func Test${1:Name}(t *testing.T) {',
                     '\ttests := []struct {', '\t\tname string', '\t}{',
                     '\t\t{name: "${2:case}"},', '\t}', '',
                     '\tfor _, tt := range tests {',
                     '\t\tt.Run(tt.name, func(t *testing.T) {', '\t\t\t$0', '\t\t})',
                     '\t}', '}'],
        },
        'Go: Main function': {
            'prefix': 'gomain',
            'body': ['func main() {', '\t$0', '}'],
        },
    }
    prefixes = {value.get('prefix') for value in json.loads(jsonc(text)).values()
                if isinstance(value, dict) and isinstance(value.get('prefix'), str)}
    return merge_settings(text, {key: value for key, value in snippets.items()
                                 if value['prefix'] not in prefixes})


def add_shortcut(text, key, label):
    action = ['task::Spawn', {'task_name': label}]
    for group in json.loads(jsonc(text)):
        bindings = group.get('bindings', {})
        if key in bindings:
            if bindings[key] != action:
                print(f'Shortcut {key} already in use. Run "{label}" from the task picker.')
            return text
    return insert_items(text, [render({'context': 'Workspace && !Terminal', 'bindings': {key: action}})], 0)


def config_changes(config, zshrc, gobin, gopls, *, extension_only=False):
    root = config / 'go-workflow'
    binary = root / 'zed-go'
    module = ['module', '${ZED_DIRNAME:.}']
    tasks = [
        task('go', PACKAGE_TEST_TASK, ['test', '.'], cwd='$ZED_DIRNAME', save='all'),
        task(binary, 'Go: Test module', module + ['go', 'test', './...'], save='all'),
        task(binary, 'Go: Race test module', module + ['go', 'test', '-race', './...'], save='all'),
        task(binary, 'Go: Vet module', module + ['go', 'vet', './...'], save='all'),
        task(binary, 'Go: Lint module', module + ['golangci-lint', 'run', './...'], save='all'),
        task('go', 'Go: Run current package', ['run', '.'], cwd='$ZED_DIRNAME', save='all'),
    ]
    changes = {}

    def update(path, default, transform):
        old = path.read_text() if path.exists() else None
        try:
            new = transform(old if old is not None else default)
        except (ValueError, AttributeError) as error:
            raise ValueError(f'{path}: {error}') from error
        if old != new:
            changes[path] = new

    update(config / 'settings.json', '{}\n', lambda text: merge_settings(
        text, settings(gopls, binary, extension_only=extension_only), overwrite=('code_lens',)))
    if extension_only:
        return changes, binary
    update(config / 'tasks.json', '[]\n', lambda text: update_array(
        text, tasks, lambda existing, item: any(old.get('label') == item['label'] for old in existing)))
    update(config / 'keymap.json', '[]\n', lambda text: add_shortcut(text, 'ctrl-alt-t', PACKAGE_TEST_TASK))
    update(config / 'snippets' / 'go.json', '{}\n', update_snippets)
    profile = (f'_zed_go_bin={shlex.quote(str(binary))}\n'
               f'_zed_go_tools={shlex.quote(str(gobin))}\n' + (HERE / 'go.zsh').read_text())
    update(root / 'go.zsh', '', lambda _: profile)

    source = f'source {shlex.quote(str(root / "go.zsh"))}'

    def add_source(text):
        if source in text.splitlines():
            return text
        return text.rstrip('\n') + '\n\n# Zed Go workflow\n' + source + '\n'

    update(zshrc, '', add_source)
    return changes, binary


def atomic_write(path, data, mode=None):
    path = path.resolve()
    path.parent.mkdir(parents=True, exist_ok=True)
    if mode is None:
        mode = stat.S_IMODE(path.stat().st_mode) if path.exists() else 0o600
    with tempfile.NamedTemporaryFile(dir=path.parent, delete=False) as out:
        temporary = Path(out.name)
        try:
            out.write(data)
            out.flush()
            temporary.chmod(mode)
            temporary.replace(path)
        finally:
            temporary.unlink(missing_ok=True)


def install_icon_assets(source, extension):
    assets = sorted((source / 'icons').rglob('*.svg')) + sorted((source / 'icon_themes').glob('*.json'))
    changed = False
    for path in [*assets, source / 'extension.toml']:
        target = extension / path.relative_to(source)
        content = path.read_bytes()
        if not target.is_file() or target.read_bytes() != content:
            atomic_write(target, content)
            changed = True
    return changed


def register_extension(link, extension, *, refresh):
    if link.is_symlink():
        if link.resolve() != extension.resolve():
            raise RuntimeError(f'Another installation already occupies {link}')
        if not refresh:
            return
    elif link.exists():
        raise RuntimeError(f'Another installation already occupies {link}')
    link.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(dir=link.parent.parent) as staging:
        updated_link = Path(staging) / link.name
        updated_link.symlink_to(extension.resolve(), target_is_directory=True)
        updated_link.replace(link)


def install_icons_only(config, source, extension, extension_link, theme_choice, dry_run):
    path = config / 'settings.json'
    old = path.read_text() if path.exists() else None
    theme = ICON_THEMES[theme_choice] if theme_choice else ICON_THEME
    new = merge_settings(old if old is not None else '{}\n', {'icon_theme': theme},
                         overwrite=('icon_theme',) if theme_choice else ())
    if dry_run:
        print(f'Would update the icon themes in {extension_link}')
        if old != new:
            print(f'Would select {theme} in {path}')
        return
    if old is not None and old != new:
        backups = config / 'go-workflow' / 'backups' / datetime.now().strftime('%Y%m%d-%H%M%S-%f')
        backup = backups / 'settings.json'
        atomic_write(backup, old.encode(), 0o600)
        print('Backup:', backup)
    assets_changed = install_icon_assets(source, extension)
    register_extension(extension_link, extension, refresh=assets_changed)
    if old != new:
        atomic_write(path, new.encode())
    if old != new or theme_choice:
        print(f'{theme} selected in Zed.')
    else:
        print('Go Workbench icon themes updated.')


def build_go_server(go, workdir):
    compiled = Path(workdir) / 'zed-go'
    subprocess.run([go, 'build', '-trimpath', '-o', compiled, '.'], check=True, cwd=HERE)
    return compiled


def release_info(source):
    match = re.search(r'^version\s*=\s*"([0-9]+\.[0-9]+\.[0-9]+)"$',
                      (source / 'extension.toml').read_text(), re.MULTILINE)
    if not match:
        raise RuntimeError('The extension manifest is missing a release version.')
    system = {'Darwin': 'darwin', 'Linux': 'linux'}.get(platform.system())
    machine = {'arm64': 'arm64', 'aarch64': 'arm64', 'x86_64': 'amd64', 'amd64': 'amd64'}.get(platform.machine())
    if not system or not machine:
        raise RuntimeError('There is no prebuilt release for this operating system or architecture.')
    return 'v' + match[1], f'{system}-{machine}'


def release_binaries(source, archive_arg, workdir):
    version, target = release_info(source)
    if archive_arg:
        archive = Path(archive_arg).expanduser()
    else:
        asset = f'go-extension-for-zed-{target}.tar.gz'
        archive = Path(workdir) / asset
        subprocess.run(['curl', '--fail', '--location', '--silent', '--show-error',
                        '--connect-timeout', '15', '--max-time', '120', '--output', archive,
                        f'{REPOSITORY}/releases/download/{version}/{asset}'], check=True)
    with tarfile.open(archive, 'r:gz') as package:
        members = {member.name: member for member in package}
        for name, limit in {'VERSION': 64, 'PLATFORM': 64, 'zed-go': 64 << 20, 'extension.wasm': 32 << 20}.items():
            member = members.get(name)
            if member is None or not member.isfile() or not 0 < member.size <= limit:
                raise RuntimeError(f'Invalid {name} in release archive {archive}.')
        if package.extractfile(members['VERSION']).read().strip() != version.encode():
            raise RuntimeError(f'Use a release archive for {version} with this checkout.')
        if package.extractfile(members['PLATFORM']).read().strip() != target.encode():
            raise RuntimeError(f'Use a release archive for {target} on this machine.')
        binary = package.extractfile(members['zed-go']).read()
        wasm = package.extractfile(members['extension.wasm']).read()
    if wasm[:8] != b'\x00asm\x0d\x00\x01\x00':
        raise RuntimeError('The release archive does not contain a Zed WebAssembly component.')
    return binary, wasm


def install_go_tools(go, extension, extension_link, dry_run):
    if not extension_link.is_symlink() or not (extension / 'extension.wasm').is_file():
        raise RuntimeError('Install the full Zed Go profile before upgrading the Go tools.')
    binary = extension.parent / 'zed-go'
    if dry_run:
        print(f'Would update the Go server at {binary} and reload {extension_link}')
        return
    with tempfile.TemporaryDirectory() as workdir:
        binary_data = build_go_server(go, workdir).read_bytes()
        binary_changed = not binary.is_file() or binary.read_bytes() != binary_data
        if binary_changed:
            atomic_write(binary, binary_data, 0o755)
    register_extension(extension_link, extension, refresh=binary_changed)
    print('Go tools updated. Open a Go file in Zed to see the available Code Lens actions.')


def zed_data_dir():
    if platform.system() == 'Darwin':
        return Path.home() / 'Library/Application Support/Zed'
    return Path(os.environ.get('XDG_DATA_HOME') or Path.home() / '.local/share') / 'zed'


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--dry-run', action='store_true', help='show affected files without writing')
    modes = parser.add_mutually_exclusive_group()
    modes.add_argument('--extension-only', action='store_true',
                       help='install the extension and its Go settings without the full editor and Zsh profile')
    modes.add_argument('--icons-only', action='store_true', help='update the icon theme without rebuilding Go or Rust')
    parser.add_argument('--icon-theme', choices=ICON_THEMES, help='update the icons and select a theme')
    modes.add_argument('--go-tools-only', action='store_true', help='rebuild only the native Go server for the installed extension')
    parser.add_argument('--release', nargs='?', const='', metavar='ARCHIVE',
                        help='install a prebuilt release, optionally from a local archive')
    parser.add_argument('--skip-gopls', action='store_true', help='skip downloading gopls')
    parser.add_argument('--zed-data-dir', type=Path, default=zed_data_dir(),
                        help='Zed data directory (use the same path for Zed --user-data-dir)')
    args = parser.parse_args()
    if args.release is not None and (args.icons_only or args.icon_theme or args.go_tools_only):
        parser.error('--release requires a full or extension-only install')
    if platform.system() not in ('Darwin', 'Linux'):
        parser.error('This installer supports macOS and Linux.')
    config = Path(os.environ.get('XDG_CONFIG_HOME') or Path.home() / '.config') / 'zed'
    source = HERE / 'extension'
    extension = config / 'go-workflow' / EXTENSION_ID
    extension_link = args.zed_data_dir.resolve() / 'extensions' / 'installed' / EXTENSION_ID
    if (extension_link.exists() or extension_link.is_symlink()) and extension_link.resolve() != extension.resolve():
        raise RuntimeError(f'Another installation already occupies {extension_link}')
    if args.icons_only or args.icon_theme:
        if not (extension / 'extension.wasm').is_file():
            raise RuntimeError('Install the extension before updating its icon themes.')
        install_icons_only(config, source, extension, extension_link, args.icon_theme, args.dry_run)
        return

    zshrc = Path(os.environ.get('ZDOTDIR') or Path.home()) / '.zshrc'
    go = shutil.which('go')
    if go is None:
        raise RuntimeError('Go was not found on PATH. Run the installer from a terminal where go version works.')
    if args.go_tools_only:
        install_go_tools(go, extension, extension_link, args.dry_run)
        return
    gobin, gopath = subprocess.check_output([go, 'env', 'GOBIN', 'GOPATH'], text=True).splitlines()
    gobin = Path(gobin) if gobin else Path(gopath.split(os.pathsep)[0]) / 'bin'
    gopls = shutil.which('gopls', path=os.pathsep.join((str(gobin), os.environ.get('PATH', ''))))
    cache = args.zed_data_dir / 'languages' / 'gopls'
    cached_gopls = any(path.is_file() and os.access(path, os.X_OK) for path in cache.glob('gopls_*'))
    download_gopls = not (gopls or cached_gopls or args.skip_gopls)
    changes, binary = config_changes(config, zshrc, gobin, gopls, extension_only=args.extension_only)
    if args.dry_run:
        if args.release is not None:
            version, target = release_info(source)
            print(f'Would install release {version} for {target}')
        for path in [*changes, binary, extension_link]:
            print(f'Would update {path}')
        if download_gopls:
            print('Would install gopls into', gobin)
        return

    with tempfile.TemporaryDirectory() as workdir:
        if args.release is None:
            print('Building the Go server and Zed extension…', flush=True)
            binary_data = build_go_server(go, workdir).read_bytes()
            wasm_data = build_extension(source, Path(workdir)).read_bytes()
        else:
            print('Loading the prebuilt Go server and Zed extension…', flush=True)
            binary_data, wasm_data = release_binaries(source, args.release, workdir)
        if download_gopls:
            result = subprocess.run([go, 'install', 'golang.org/x/tools/gopls@latest'], cwd=workdir)
            candidate = gobin / 'gopls'
            if result.returncode == 0 and candidate.is_file():
                changes, binary = config_changes(
                    config, zshrc, gobin, candidate, extension_only=args.extension_only)
            else:
                print('gopls installation failed. Retry this installer to enable it.', file=sys.stderr)

        backups = config / 'go-workflow' / 'backups' / datetime.now().strftime('%Y%m%d-%H%M%S-%f')
        for path in changes:
            if path.exists():
                backup = backups / ('shell/.zshrc' if path == zshrc else path.relative_to(config))
                atomic_write(backup, path.read_bytes(), 0o600)
        wasm = extension / 'extension.wasm'
        rebuild = (not binary.is_file() or binary.read_bytes() != binary_data
                   or not wasm.is_file() or wasm.read_bytes() != wasm_data)
        atomic_write(binary, binary_data, 0o755)
        atomic_write(wasm, wasm_data)
        assets_changed = install_icon_assets(source, extension)
        for path, content in changes.items():
            atomic_write(path, content.encode())
            print('Updated', path)
        if backups.exists():
            print('Backups:', backups)
        register_extension(extension_link, extension, refresh=rebuild or assets_changed)
        print('Installed Go Package on Open. Create an empty Go file using New File in Zed.')


if __name__ == '__main__':
    try:
        main()
    except (OSError, RuntimeError, ValueError, tarfile.TarError, subprocess.CalledProcessError) as error:
        sys.exit(str(error))
