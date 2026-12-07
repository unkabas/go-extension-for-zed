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

| Action | Where it appears | What it does |
| --- | --- | --- |
| **Add Email string to User** | Above `User{Email: email}` or `user.Email = email` | Adds a missing field when its type can be resolved in the file that declares the struct. |
| **Implement Repository on \*Postgres** | Above `return &Postgres{}`, `var _ Repository = &Postgres{}`, or a similar use | Generates missing methods with the interface's signatures in the file that declares the receiver. Hover over the usage to see the signatures first. |
| **Create Find on Postgres** | Above a missing call such as `return repo.Find(ctx, id)` | Infers the signature, adds a method to the receiver's file, and opens it for editing. Hover to preview the signature. |
| **Generate fake for Repository** | Above a named interface declaration | Creates a package-local fake in a test file with typed callbacks such as `FindFunc` and recorded arguments such as `FindCalls`. |
| **Create test TestPostgres_Save** | Above a Go function or method without a matching test | Adds a skipped `testing.T` skeleton to the paired `_test.go` file and opens it at the test body. |
| **Open test TestPostgres_Save** | Above a Go function or method with a matching test | Opens the matching test. **Open source** on the test takes you back. |
| **Run test TestPostgres_Save** | Next to **Open test** | Runs just that test using open Go buffers in the same directory. The result appears in Zed, with output in the language-server log. |

The extension also inserts the `package` declaration when you open a new empty Go file. It looks at neighboring files and follows the package naming convention for tests. A new `main.go` in an empty directory gets a `main` function.

Interface generation currently targets non-generic Go receivers declared in the same package as the usage. It skips existing methods that have conflicting signatures. Generated method bodies contain a `panic` placeholder. Test skeletons use `t.Skip` until you add assertions. Existing test navigation uses conventional names such as `TestSave` and `TestPostgres_Save`. Create Method requires a concrete, non-generic receiver in the same package and enough context to infer the results. For a short declaration, an immediate return of the new variables lets the action use the enclosing function's result types.

Configure a fake's callbacks before invoking the code under test, then inspect its call records after the calls finish. Variadic arguments are copied into the call record.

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
python3 install.py --extension-only --dry-run
```

The root package builds the `zed-go` CLI and language server. `extension/` contains the Zed manifest, Rust launcher and icon themes. Use `--go-tools-only` to iterate on Go and run the full installer again after changing the launcher or manifest. The installer uses `XDG_CONFIG_HOME` and accepts `--zed-data-dir`, so you can test with an isolated Zed profile.

## Publish a release

Keep the versions in `extension/extension.toml` and `extension/Cargo.toml` in sync. Push a matching `vMAJOR.MINOR.PATCH` tag to start the release workflow. It runs the Go checks, builds the WebAssembly extension, and publishes macOS and Linux archives for ARM64 and x86-64.

If Zed launches the extension without a configured `zed-go` path or a copy on PATH, the launcher selects the archive for its platform from the release matching its extension version.
