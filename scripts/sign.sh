#!/usr/bin/env bash
# Code-signs one finished binary. Called by build.sh: $1 = path, $2 = os.
# Everything comes from the environment (CI secrets or your keychain), never from the repo. With
# nothing set it says "unsigned" and exits 0, so local builds keep working.
#
#   macOS    SIGN_IDENTITY="Developer ID Application: NAME (TEAMID)"   -> codesign, hardened runtime, timestamp
#   Windows  WIN_SIGN_PFX=<path to .pfx>  WIN_SIGN_PASS=<password>      -> osslsigncode (Linux/mac) or signtool (Windows)
#   Linux    nothing needed (updates are checked with the release signature, see jarvis-release)
#
# Why it matters: macOS ties Screen Recording and Accessibility permission to the code signature. An
# ad-hoc signed build gets a NEW identity on every build, so the person must re-grant after each update.
# With a Developer ID the identity stays the same and the grants survive updates.
set -euo pipefail
bin="$1"; os="$2"

case "$os" in
  darwin)
    if [ -n "${SIGN_IDENTITY:-}" ] && command -v codesign >/dev/null; then
      codesign --force --options runtime --timestamp -s "$SIGN_IDENTITY" "$bin"
      codesign --verify --strict "$bin" && echo "    signed (Developer ID): $bin"
    elif command -v codesign >/dev/null; then
      # lipo leaves the Intel slice unsigned, and macOS then never honours Accessibility for the binary.
      codesign --force -s - -i com.jarvis.supporthost.helper "$bin"
      codesign --verify --strict "$bin" && echo "    signed (ad-hoc): $bin"
    else
      echo "    UNSIGNED mac binary (build on a Mac to sign): $bin"
    fi ;;
  windows)
    if [ -n "${WIN_SIGN_PFX:-}" ]; then
      if command -v osslsigncode >/dev/null; then
        osslsigncode sign -pkcs12 "$WIN_SIGN_PFX" -pass "${WIN_SIGN_PASS:-}" -h sha256 \
          -t http://timestamp.digicert.com -in "$bin" -out "$bin.signed" && mv "$bin.signed" "$bin"
        echo "    signed (Authenticode): $bin"
      elif command -v signtool >/dev/null; then
        signtool sign /fd SHA256 /f "$WIN_SIGN_PFX" /p "${WIN_SIGN_PASS:-}" /tr http://timestamp.digicert.com /td SHA256 "$bin"
      else
        echo "    WIN_SIGN_PFX is set but neither osslsigncode nor signtool is installed: left UNSIGNED: $bin" >&2
        exit 1
      fi
    else
      echo "    UNSIGNED windows binary (set WIN_SIGN_PFX + WIN_SIGN_PASS): $bin"
    fi ;;
  *) echo "    (no signing needed for $os: $bin)" ;;
esac
