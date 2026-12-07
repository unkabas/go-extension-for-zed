# Loaded by .zshrc. The installer prepends the paths to the helper and Go tools.
case ":$PATH:" in
  *":$_zed_go_tools:"*) ;;
  *) export PATH="$PATH:$_zed_go_tools" ;;
esac

if ! whence gonew >/dev/null; then
  function gonew { "$_zed_go_bin" -open "$@"; }
fi
if ! whence got >/dev/null; then
  function got { "$_zed_go_bin" module . go test "$@" ./...; }
fi
if ! whence gotp >/dev/null; then
  function gotp { command go test "$@" .; }
fi
if ! whence gotv >/dev/null; then
  function gotv { "$_zed_go_bin" module . go test -v -count=1 "$@" ./...; }
fi
if ! whence gotr >/dev/null; then
  function gotr { "$_zed_go_bin" module . go test -race "$@" ./...; }
fi
if ! whence golint >/dev/null; then
  function golint { "$_zed_go_bin" module . golangci-lint run "$@" ./...; }
fi
if ! whence gorun >/dev/null; then
  function gorun {
    if (( $# == 0 )); then
      command go run .
    else
      command go run "$@"
    fi
  }
fi
