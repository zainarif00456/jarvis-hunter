#!/usr/bin/env bash
# Notarizes and staples a signed .dmg so Gatekeeper opens it without "Open Anyway".
# Needs a Mac, a Developer ID signature (see sign.sh) and ONE of:
#   NOTARY_PROFILE=<name of a `xcrun notarytool store-credentials` profile>
#   APPLE_ID + APPLE_TEAM_ID + APPLE_APP_PASSWORD
# With none of them it says so and exits 0.
set -euo pipefail
dmg="$1"
if ! command -v xcrun >/dev/null; then echo "    not on a Mac: $dmg left un-notarized"; exit 0; fi
if [ -n "${NOTARY_PROFILE:-}" ]; then
  xcrun notarytool submit "$dmg" --keychain-profile "$NOTARY_PROFILE" --wait
elif [ -n "${APPLE_ID:-}" ] && [ -n "${APPLE_TEAM_ID:-}" ] && [ -n "${APPLE_APP_PASSWORD:-}" ]; then
  xcrun notarytool submit "$dmg" --apple-id "$APPLE_ID" --team-id "$APPLE_TEAM_ID" --password "$APPLE_APP_PASSWORD" --wait
else
  echo "    no notary credentials: $dmg is NOT notarized (first open needs 'Open Anyway')"; exit 0
fi
xcrun stapler staple "$dmg"
