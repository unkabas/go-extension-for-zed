# go-extension-for-zed

Go tooling for Zed with clickable code actions, test generation and runs, and Go-specific file and folder icons. The extension runs alongside `gopls`.

## Install

Use a current version of Zed, Go 1.25 or newer, and Python 3.9 or newer. The installer targets macOS and Linux. It builds the native Go server and Zed's WebAssembly extension locally. On macOS, the installer can download a temporary Rust toolchain. On Linux, install Rust with Rustup and run `rustup target add wasm32-wasip2` first.

```sh
git clone https://github.com/unkabas/go-extension-for-zed.git
cd go-extension-for-zed
python3 install.py --extension-only
```

To install prebuilt binaries after a release is published, check out its tag and add `--release`. The installer selects the matching macOS or Linux build. You can also pass a downloaded release archive as `--release /path/to/archive.tar.gz`.

Open a Go project in Zed. The installer enables Code Lens and adds the extension to the Go language servers. To install the full setup with a JetBrains keymap, Go tasks, snippets and Zsh commands, run `python3 install.py` instead. Both modes merge settings into the existing JSONC and back up changed files. Use `--dry-run` to preview the paths.

## What you can click

Open a Go file and use the Code Lens links above the relevant declarations and statements. Hover for details. Selected-field constructors and **Usages** are also available from Zed's code actions menu.

| Action | Where to use it |
| --- | --- |
| **Implementations** / **Implements** | Navigate between interfaces and the types or methods that satisfy them. Choose a result when there are several. |
| **Usages** | Use the code actions menu on a function, method or type declaration. Results show the filename and line. |
| **Handle error** | Replace an ignored error in a short assignment such as `user, _ := repo.Find(id)`. The guard returns the zero values required by the enclosing function. |
| **Wrap error** | Inside a checked error branch, wrap the returned error with `fmt.Errorf` and `%w`. Edit the context message at the cursor. |
| **Add field**, **Create struct**, **Create function**, **Create method** | Generate a declaration from a literal or call when the required types are available. Hover to see the inferred signature. |
| **Implement interface** / **Generate fake** | Generate missing methods on a concrete receiver or create a fake with typed callbacks and recorded arguments in a test file. |
| **Generate constructor** | Generate a constructor for a struct. Select field names in the editor and use code actions to generate a constructor for those fields only. |
| **Generate mapper** | Generate a mapper between same-package `User` and `UserDTO` types. The preview lists mapped fields and fields that need manual handling. |
| **Add JSON tags** | Preview snake_case tags for eligible exported fields. Existing JSON tags and other tag keys are preserved. |
| **Create test**, **Create table test**, **Create benchmark** | Add a skipped skeleton in the paired test file. |
| **Open test**, **Run test**, **Rerun failed** | Navigate to or run a matching test from its source function. Use **Open failure** to jump to a reported source line. |

For a keyboard-free debug flow, choose **Open TestName for debugging** in the source function's code actions. Then use **+** in Zed's Debugger panel to select the Go test, or use Zed's debug action in the test gutter. These actions use the installed Delve integration. Zed's built-in Go code actions also provide **Fill** for struct literals and **Rename** for symbols. [Go in Zed](https://zed.dev/docs/languages/go) · [Zed Debugger](https://zed.dev/docs/debugger)

Type `.iferr` after an error variable on its own line to get a typed error guard. Type `.range` after a slice, array, map, string or readable channel to expand it into a loop.

Navigation uses `gopls` from PATH or Zed's standard cache when available, and includes open Go buffers in the workspace. The same-package navigation works with the Go server alone. Test runs use unsaved Go buffers in the package or workspace. Generated method bodies include a TODO placeholder, and fake callbacks should be configured before calling the fake.

Opening a new empty Go file inserts its package declaration based on its directory. A new `main.go` in an empty directory gets a `main` function.

## Update

```sh
git pull --ff-only
python3 install.py --extension-only
```

Use the same install mode you chose originally. Use `python3 install.py --go-tools-only` for updates to the Go server alone. This is also the quickest way to rebuild the actions on a machine that already has the extension. Reopen the Go workspace if Zed has kept an earlier language-server process running.

## Icons and terminal tools

Choose **Go Workbench** or **Go Workbench ASCII** through Zed's icon theme selector, or run one of these commands to switch and save a settings backup.

```sh
python3 install.py --icon-theme workbench
python3 install.py --icon-theme ascii
```

Go Workbench covers Go, module files, Docker, SQL, Protobuf, JSON, YAML and common web files. Folders such as `cmd`, `internal`, `testdata` and `migrations` have their own icons.

The full installer adds **Go: …** tasks for testing, running, vetting and linting. The Go snippets `goerr`, `gotestfn`, `gotable` and `gomain` are available through completion. Open a new Zsh shell to use the commands.

| Command | Action |
| --- | --- |
| `gonew handler` | Create `handler.go` and open it in Zed. |
| `gonew -package api internal/api/handler` | Create a Go file with an explicit package. |
| `got`, `gotv`, `gotr` | Run module tests, verbose tests or race tests. |
| `gotp -run '^TestCreate$'` | Run a named test in the current package. |
| `golint`, `gorun ./cmd/api` | Run the linter or start a Go program. |

## Development

```sh
go test ./...
go vet ./...
python3 tests/smoke.py
ZED_GO_GOPLS="$(command -v gopls)" python3 tests/smoke.py
python3 install.py --extension-only --dry-run
```

The root package builds the `zed-go` CLI and language server. `extension/` contains the Zed manifest, Rust launcher and icon themes. Use `--go-tools-only` to iterate on Go and run the full installer again after changing the launcher or manifest. The installer uses `XDG_CONFIG_HOME` and accepts `--zed-data-dir`, so you can test with an isolated Zed profile.

## Publish a release

Keep the versions in `extension/extension.toml` and `extension/Cargo.toml` in sync. Push a matching `vMAJOR.MINOR.PATCH` tag to start the release workflow. It runs the Go checks, builds the WebAssembly extension, and publishes macOS and Linux archives for ARM64 and x86-64.

If Zed launches the extension without a configured `zed-go` path or a copy on PATH, the launcher selects the archive for its platform from the release matching its extension version.
