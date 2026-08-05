#!/bin/bash

set -u

SCRIPT_PATH="${BASH_SOURCE[0]}"
while [ -L "$SCRIPT_PATH" ]; do
  SCRIPT_DIR="$(cd -P "$(dirname "$SCRIPT_PATH")" >/dev/null 2>&1 && pwd)"
  SCRIPT_PATH="$(readlink "$SCRIPT_PATH")"
  case "$SCRIPT_PATH" in
    /*) ;;
    *) SCRIPT_PATH="$SCRIPT_DIR/$SCRIPT_PATH" ;;
  esac
done
APP_DIR="$(cd -P "$(dirname "$SCRIPT_PATH")" >/dev/null 2>&1 && pwd)"
NCPT_BIN="$APP_DIR/ncpt"

pause_on_error() {
  echo
  read -r -p "Press Return to close this window..." _
}

if [ "$(uname -s)" != "Darwin" ]; then
  echo "This launcher is intended for macOS."
  pause_on_error
  exit 1
fi

cd "$APP_DIR" || {
  echo "Failed to enter launcher directory: $APP_DIR"
  pause_on_error
  exit 1
}

if [ ! -f "$NCPT_BIN" ]; then
  echo "Cannot find the ncpt binary next to this launcher."
  echo "Expected: $NCPT_BIN"
  pause_on_error
  exit 1
fi

if command -v xattr >/dev/null 2>&1; then
  xattr -dr com.apple.quarantine "$SCRIPT_PATH" "$NCPT_BIN" 2>/dev/null || true
fi

chmod +x "$NCPT_BIN" 2>/dev/null || true

"$NCPT_BIN"
status=$?
if [ "$status" -ne 0 ]; then
  echo
  echo "ncpt exited with status $status."
  echo "If macOS blocked this launcher before it could run, right-click this .command file and choose Open once, then run it again."
  pause_on_error
fi
exit "$status"
