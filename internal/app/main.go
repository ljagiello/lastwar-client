package app

import (
	"cmp"
	"crypto/rsa"
	"errors"
	"flag"
	"fmt"
	"io"
	"lastwar-client/internal/auth"
	"lastwar-client/internal/crypto"
	"lastwar-client/internal/game"
	"lastwar-client/internal/gsl"
	"lastwar-client/internal/session"
	"lastwar-client/internal/shumei"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Run is the CLI entry point, invoked by cmd/lastwar-client. It was package main's func
// main() before the codebase was reorganized into layered packages.
func Run() {
	// Install a JSON slog handler as the very first thing main() does -- before declaring ANY
	// flag, and in particular before -config's below, whose help text calls
	// defaultSessionConfigPath() -> stateFilePath() -> os.UserHomeDir(), which itself slog.Warns if
	// $HOME is unset/undeterminable. Flag declaration always runs, on every single invocation
	// (including -h/-help/-version/-no-config), so without this, that warning would fire through
	// Go's plain-text default slog handler -- installed implicitly until something calls
	// slog.SetDefault -- producing one stray non-JSON line in an otherwise all-JSON log stream on
	// every run. This uses slog's default level (Info, since HandlerOptions is nil) as a
	// placeholder purely to get JSON formatting in place immediately; it's replaced a few lines
	// below, once -log-level has actually been parsed, with the correctly-leveled handler -- so
	// nothing here needs to duplicate parseLogLevel or otherwise reorder when flags are parsed.
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))

	// A plain flag.String/Bool/Int + flag.Parse() would use the package-level
	// flag.CommandLine, which is constructed with ExitOnError -- on a bad flag
	// (unknown flag, bad value) that calls os.Exit(2) directly, colliding with
	// this program's own contract that exit code 2 means "confirmed
	// server-side auth rejection" (see the ErrAuthRejected handling below).
	// ContinueOnError instead hands the parse error back to us so we can pick
	// a non-colliding exit code.
	//
	// filepath.Base(os.Args[0]), not the raw os.Args[0]: the raw invocation path varies with
	// however the binary happened to be invoked (e.g. "/tmp/lwc", "./lastwar-client",
	// "/usr/local/bin/lastwar-client"), and FlagSet's name is what -h/-help and every parse-error
	// usage message prints as "Usage of X:" -- a stable program name there reads as intentional
	// documentation, not an accident of $0.
	fs := flag.NewFlagSet(filepath.Base(os.Args[0]), flag.ContinueOnError)
	// Suppress flag.FlagSet's own built-in stderr output entirely -- both its failf()-then-usage
	// dump on a genuine parse error (unknown flag, bad value, missing argument) and its Usage()
	// call on -h/-help -- so neither can print a raw plain-text line into the otherwise all-JSON
	// log stream the placeholder handler above exists to guarantee. Round 33 fix: this was the
	// one remaining case, after round 32 covered every explicit slog.Error/slog.Warn call site in
	// this file, that this file's own JSON-log-stream invariant didn't actually cover -- flag's
	// internal output happens INSIDE fs.Parse, before this function ever sees the returned error,
	// so no error-handling branch here could intercept it. Both suppressed cases are handled
	// explicitly below instead: -h/-help re-enables output and calls fs.Usage() itself, byte-for-
	// byte reproducing the original human-readable text (still not JSON -- this is intentional,
	// documented help output for a human, not a machine-log diagnostic; see wantJSON:false on the
	// help-flag cases in TestMainFlagParseExitCodes for why this line is deliberately drawn here
	// and not extended to hide -h/-help's own text too); a real parse error instead logs the
	// error's own message via slog.Error, structured like every other fatal diagnostic in main().
	fs.SetOutput(io.Discard)
	email := fs.String("email", "", "account email to bind the guest identity to via email verification; if omitted and no loginKey is on file yet, the run silently stays on a fresh guest identity (no account binding, no error)")
	codePipe := fs.String("code-pipe", "", "path to a FIFO to read the verification code from (blocks open until a writer connects); if empty, reads from stdin")
	collect := fs.Bool("collect", false, "collect resources from every confirmed building type, plus the Armed Truck/Overlord idle rewards, greeting city visitors, helping alliance members, claiming all mail and alliance gifts, donating to the recommended alliance tech, and both once-a-day VIP claims, after login")
	listBuildings := fs.Bool("list-buildings", false, "print every owned building's details (a summary line, a per-type line, and a per-instance line with uuid/level/pointId and a full raw redacted dump -- not just id/type/level) to stdout. NOTE: this print already happens by DEFAULT whenever -collect is NOT passed -- this flag only matters when -collect IS also passed, where it forces the same print to happen alongside collection instead of being skipped; the process still exits after -collect/-list-buildings finish (assuming -collect, if passed, didn't fail fatally first) unless -interactive is also set")
	interactive := fs.String("interactive", "", "stay connected and read ad-hoc test commands from this control FIFO instead of exiting; only flat scalar param values (strings/bools/numbers; an integer that fits 32 bits is an SFS Int, a larger one a Long, and a key suffix :i/:l/:d/:s/:b picks the type, e.g. {\"uuid:l\":42}) are supported -- nested JSON objects/arrays are rejected with a logged error and abort the whole send (see interactive.go)")

	csIP := fs.String("cs-ip", "", "skip normal login; reconnect directly to this ip (pipe-delimited ok) using an already-known role (from accountArr/push.account.login.new). Optional when an access token is given (-cs-at or a session config): without -cs-ip/-cs-port or a session config ip/port, GSL getserverlist looks the role's game server up, and it does so again if the given address doesn't answer")
	csPort := fs.Int("cs-port", 0, "port for -cs-ip -- must be a positive value; runtime validation rejects 0 or a negative port before ever attempting to dial (see runCrossServerTest's own port <= 0 check), producing a clear error instead of a cryptic OS-level dial failure. Optional, like -cs-ip")
	csZone := fs.String("cs-zone", "", "zone for -cs-ip, e.g. APS1234")
	csGameUid := fs.String("cs-gameuid", "", "composite gameUid for -cs-ip -- also sent on every -cs-rt GSL opt=refresh call, unlike -cs-zone (which only matters for -cs-ip): gameUid is passed to gsl.GetServerList unconditionally, so it matters even for a bare -cs-rt with no -cs-ip at all")
	csDeviceID := fs.String("cs-deviceid", "", "override deviceId (e.g. a real device's, extracted from its local PlayerPrefs) instead of this Go client's own persisted one")
	csShumei := fs.String("cs-shumei", "", "real shumeiBoxId anti-fraud fingerprint token, if known")
	csShumeiGen := fs.Bool("cs-shumei-gen", false, "generate a shumeiBoxId via the ShuMei deviceprofile/v4 endpoint when none is given (empty -cs-shumei and no session-config shumeiBoxId); makes one extra HTTPS call before login, using the same deviceId as the Login request, and keeps the fingerprint's per-install values (Android ID, MediaDrm ID, install times, last minted box ID) in the session config's shumeiInstall so later runs report the same phone; ignored in iOS mode (-cs-ios or a session config's iosMode), since the fingerprint it registers is an Android device profile")
	csShumeiSSID := fs.String("cs-shumei-ssid", "", "with -cs-shumei-gen, report this Wi-Fi SSID (a30) in the ShuMei fingerprint. By default the fingerprint carries no Wi-Fi details, like a real Last War install: the SDK reads them only with the location permission, which Last War doesn't request. Setting this or -cs-shumei-bssid also reports the host's LAN IPv4 as the Wi-Fi IP (a31)")
	csShumeiBSSID := fs.String("cs-shumei-bssid", "", "with -cs-shumei-gen, report this Wi-Fi access point MAC (BSSID, a19) in the ShuMei fingerprint; see -cs-shumei-ssid")
	csShumeiBoot := fs.String("cs-shumei-boot", "", "with -cs-shumei-gen, the device boot time the ShuMei fingerprint reports (a40), RFC 3339, e.g. 2026-10-01T12:20:43Z; its uptime fields count from it. Default: the host's real boot time")
	csRt := fs.String("cs-rt", "", "if set, first does a GSL opt=refresh call with this refresh token to obtain a fresh access token before reconnecting -- IF the refresh response includes a non-empty server list, it REPLACES any explicitly-passed -cs-ip/-cs-port/-cs-zone/-cs-gameuid, and IF it includes a fresh access token, that REPLACES any explicitly-passed -cs-at; either can come back empty, in which case the corresponding -cs-* value passed here (or loaded from a session config) is used unchanged instead -- a warning is logged when that leaves a possibly-stale -cs-at in place with no refresh. If BOTH come back empty (no fresh access token AND no server list), that is NOT a graceful fallback: it is treated as a likely-rejected/expired refresh token and exits with code 2")
	csAt := fs.String("cs-at", "", "raw access token to send directly as p.at (e.g. one captured live from a real client) -- one anonymous check-version call is still made, as the build the Login claims (for the Login resVersion, and the gate host and RSA key of any GSL call); GSL is called only to refresh (-cs-rt, or a session config's refresh token) or to look the game server up when no address is given or it doesn't answer; a mid-login serverInfo redirect reuses the same token, as the real client does")
	csIOS := fs.Bool("cs-ios", false, "use the iOS client identity for every server call this run makes (check-version, GSL platform, Login packageName/packageSign/platform/pf/psh, and account.login.new) instead of Android. Applies to a reconnect and, on its own, to the guest/email login and -own-device-session. An access token is bound to the platform it was issued for")
	handshake := fs.Bool("handshake", false, "experimental: send the vanilla SFS2X pre-Login Handshake (action=0) before Login -- see conn.go:DoHandshake")
	configPath := fs.String("config", "", "path to a session config JSON (see config.example.json); if unset, auto-loads "+defaultSessionConfigPath()+" when present. Explicit -cs-* flags override individual config fields.")
	noConfig := fs.Bool("no-config", false, "skip loading any session config, even the default file -- for a plain guest/email-flow run when a session config is also present")
	decodeStream := fs.String("decode-stream", "", "decode a reassembled raw TCP byte stream file (see docs/capturing-and-decoding-traffic.mdx) and print every SFS2X packet, then exit -- no login, no network connection at all")
	decodeLabel := fs.String("decode-label", "", "prefix label for -decode-stream output lines, e.g. \"c2s\" or \"s2c\" (default: \"stream\")")
	logLevel := fs.String("log-level", "info", "log verbosity: debug, info, warn (or its alias warning), or error")
	version := fs.Bool("version", false, "print build info and exit")
	runFeature := fs.String("run", "", "after login, run only this optional feature (see -list-features) once, even if the session config doesn't enable it, log its responses, and exit -- the live validation step before enabling a feature in the session config")
	runAnyway := fs.Bool("run-anyway", false, "with -run, run the feature even when today's Alliance Duel holds it (it scores duel points only on other days)")
	clearTripwire := fs.Bool("clear-tripwire", false, "remove the diamond tripwire file next to the session config (<config>.tripwire.json, for -config or the default config), and exit. A duel, dig or supplies-search spend writes it when it sees the diamond balance fall, and while it exists every one of them refuses to run")
	listFeatures := fs.Bool("list-features", false, "list the optional features (name, default, whether the session config enables it) and exit")
	ownDeviceSession := fs.String("own-device-session", "", "EXPERIMENTAL: trade this client's own device's loginKey (state under $LASTWAR_STATE_DIR, else the home directory) for the device's own access/refresh token pair (GSL opt=login), write them as a session config to this path (0600), and exit; run that config like any other with -config. With -email, first binds the device by email verification in the same run")
	server := fs.String("server", "", "with -email, bind the account's role on this server (its number, e.g. 1, or its zone, APS1) instead of the one the account login names; the account's roles are logged after verification. Picking a role other than that one is EXPERIMENTAL (never tried live)")
	if err := fs.Parse(os.Args[1:]); err != nil {
		// flag.ContinueOnError still runs the same failf/usage path flag.ExitOnError does
		// internally -- it only differs in returning the error here instead of calling os.Exit
		// itself, which is the whole point: it lets us pick the exit code instead of colliding
		// with our own contract below. -h/-help isn't a usage error, just an explicit request for
		// that same usage text, so it keeps exiting 0 as it always did with the default FlagSet --
		// fs.SetOutput(io.Discard) above suppressed flag's own automatic Usage() call for this
		// case too, so it's reproduced explicitly here. Any real parse error (unknown flag, bad
		// value, missing argument) exits 1 rather than the colliding 2, keeping the exit-code
		// contract binary: 2 means confirmed auth rejection, everything else means "look at the
		// log" -- and, as of round 33, "the log" now actually means the log: err's own message
		// (e.g. "flag provided but not defined: -bogus") goes through slog.Error instead of the
		// plain-text dump fs.SetOutput(io.Discard) suppressed.
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(os.Stderr)
			fs.Usage()
			os.Exit(0)
		}
		slog.Error("flag parse failed", "error", err)
		os.Exit(1)
	}

	// Go's flag package stops parsing at the first token that doesn't start with '-' and silently
	// stashes everything from there on as "positional" arguments (fs.Args()) instead of treating it
	// as an error -- fs.Parse above returns a nil error for e.g. `lastwar-client collect`, exactly as
	// if "collect" were never there at all. Left unchecked, that's a real trap: the single most
	// likely real-world cause is an operator typo'ing a flag without its leading dash (e.g. `collect`
	// instead of `-collect`), and today that silently proceeds into a full guest-login run instead of
	// catching what's almost certainly a mistake.
	//
	// Round 32 fix: this used to bypass slog entirely and print via a bare fmt.Fprintf, on the
	// claim that the level-configured slog handler wasn't installed yet at this point -- but the
	// PLACEHOLDER JSON handler (main()'s very first statement, before any flag is even declared) is
	// already live here, exactly as parseLogLevel's own round-31 fix (a few lines below in this same
	// file) established for the identical situation. detectSwallowedFlagValue's diagnostic
	// (elsewhere in this file, reachable at this same point in main()'s execution) already uses
	// slog.Error correctly for a fatal flag-parsing-time error -- this now matches that precedent
	// instead of the stale fmt.Fprintf-to-stderr convention parseLogLevel no longer follows either.
	//
	// Round 37 fix: unlike detectSwallowedFlagValue's own "value" log field (which by construction
	// can only ever equal another registered flag's NAME, never arbitrary content), fs.Args() here
	// is completely unconstrained -- it's whatever token(s) happened to land after the first
	// non-'-'-prefixed one. The common case really is an innocuous typo'd flag name (e.g. "collect"
	// missing its dash), but a cron-wrapper script that drops a "-cs-at"/"-cs-shumei"/
	// "-cs-deviceid"/"-email" flag NAME while still passing its VALUE would land that value here
	// too -- and this was the one remaining sink in this file logging a possibly-sensitive value in
	// cleartext instead of length-only, breaking the length-only convention every other
	// secret-adjacent log call in this file already follows (deviceIdLen/airKeyLen/emailLen/
	// usernameLen/tokenLen). Logs only the count and total joined length now, never the content.
	if fs.NArg() > 0 {
		args := fs.Args()
		slog.Error("unexpected argument(s) (missing a leading '-' on a flag? see -help)",
			"count", len(args), "totalLen", len(strings.Join(args, " ")))
		os.Exit(1)
	}

	// -version intentionally bypasses the ignored-flags warning machinery below (decodeModeIgnoredFlags,
	// ignoredCrossServerFlags, the -config/-no-config check, the -email/-code-pipe check, and
	// warnIfDecodeLabelIgnored): it returns here, before fs.Visit populates visitedFlags below, so
	// stacking -version with any other flag (e.g. `-version -collect -cs-at X`) silently drops those
	// other flags with no warning, unlike every other no-op-flag-combination case this file otherwise
	// warns about. This is deliberate, not an oversight: stacking -version with live-run flags is an
	// unlikely real operator mistake (low real-world impact), and keeping -version's exit simple,
	// fast, and unconditional (no LEVEL-CONFIGURED slog setup -- the placeholder JSON handler
	// installed at the very top of main() is already in place regardless, but the second
	// slog.SetDefault below, which depends on parsing -log-level, is skipped here -- and no
	// fs.Visit call) is judged worth more than closing this specific gap. Don't "fix" this by
	// reordering fs.Visit() above this check without re-deriving that tradeoff first.
	if *version {
		printVersion()
		return
	}

	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: parseLogLevel(*logLevel)})))

	if *clearTripwire {
		cfgPath := *configPath
		if cfgPath == "" {
			cfgPath = defaultSessionConfigPath()
		}
		if _, err := game.ClearTripwire(game.TripwireFile(cfgPath)); err != nil {
			slog.Error("could not remove the diamond tripwire file", "error", err)
			os.Exit(1)
		}
		return
	}

	if *server != "" && *email == "" {
		slog.Warn("ignoring -server because -email is not set (it picks the role an email verification binds)")
	}
	if *ownDeviceSession != "" {
		if *email != "" {
			bindOwnDevice(*email, *codePipe, *server, *handshake, *csIOS)
		}
		if err := writeOwnDeviceSession(gsl.DefaultHTTPClient(), *ownDeviceSession, *csIOS); err != nil {
			slog.Error("own-device bootstrap failed", "error", err)
			exitIfForcedUpdate(err, nil)
			exitIfReauthNeeded(err)
			os.Exit(1)
		}
		return
	}

	csIOSSetExplicitly := false
	// csIPSetExplicitly/csPortSetExplicitly/csZoneSetExplicitly/csGameUidSetExplicitly/
	// csAtSetExplicitly/csDeviceIDSetExplicitly/csShumeiSetExplicitly mirror csIOSSetExplicitly's
	// own pattern, for the same reason: they record whether the corresponding -cs-* flag was
	// actually typed on the command line, as distinct from ending up non-empty purely because a
	// loaded session config's field is merged into it further below (the
	// mergeExplicitOrConfigString-based merge just below). Threaded into crossServerTestOpts so
	// runCrossServerTest's GSL-refresh flag-vs-config log-wording distinction can reuse this same
	// visitedFlags mechanism instead of inventing a new one -- see crossServerTestOpts' doc
	// comment. csDeviceIDSetExplicitly/csShumeiSetExplicitly are round-34 additions: -cs-deviceid
	// and -cs-shumei previously had no explicit-tracking at all, unlike every other -cs-* flag,
	// which is exactly why their config-merge (below) was still on the old bare applyOverride
	// pattern after round 33 fixed ip/port/gameuid.
	csIPSetExplicitly := false
	csPortSetExplicitly := false
	csZoneSetExplicitly := false
	csGameUidSetExplicitly := false
	csAtSetExplicitly := false
	csDeviceIDSetExplicitly := false
	csShumeiSetExplicitly := false
	// interactiveSetExplicitly mirrors the csXSetExplicitly bools above, for -interactive
	// specifically -- see warnIfInteractiveExplicitlyEmpty's own doc comment for why this needs the
	// identical "was it actually typed" tracking despite -interactive not being a -cs-* flag itself.
	interactiveSetExplicitly := false
	var visitedFlags []string

	// registeredFlagNames is every flag name actually declared on fs (regardless of whether it
	// was ever passed on the command line) -- computed once, up front, so the swallowed-flag-
	// value check inside the fs.Visit callback just below can test whether a suspicious value is
	// genuinely another flag's name, not merely a plausible-looking string. See
	// detectSwallowedFlagValue's own doc comment (round 25's Fix 1, the MAJOR finding) for the
	// full mechanism this guards against.
	registeredFlagNames := make(map[string]bool)
	fs.VisitAll(func(f *flag.Flag) { registeredFlagNames[f.Name] = true })

	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "cs-ios":
			csIOSSetExplicitly = true
		case "cs-ip":
			csIPSetExplicitly = true
		case "cs-port":
			csPortSetExplicitly = true
		case "cs-zone":
			csZoneSetExplicitly = true
		case "cs-gameuid":
			csGameUidSetExplicitly = true
		case "cs-at":
			csAtSetExplicitly = true
		case "cs-deviceid":
			csDeviceIDSetExplicitly = true
		case "cs-shumei":
			csShumeiSetExplicitly = true
		case "interactive":
			interactiveSetExplicitly = true
		}
		visitedFlags = append(visitedFlags, f.Name)

		// Read the value once into a plain local: not just to avoid three redundant
		// f.Value.String() calls below, but because flag.Value's String() is a completely
		// different, unrelated method from sfs.SFSObject's -- a plain flag value, never a decoded
		// sfs.SFSObject, so it can never carry a credential field either way -- and keeping every
		// slog/fmt sink call below working from this local instead of a literal ".String()" call
		// keeps this block out of credential_leak_lint_test.go's (deliberately blunt, name-based)
		// scan entirely, rather than needing an allowlist entry to explain that distinction.
		value := f.Value.String()

		// See detectSwallowedFlagValue's doc comment below for the full mechanism: an explicitly-
		// visited flag whose own value is itself the (dash-stripped) name of another flag actually
		// registered on fs is the unambiguous signature of Go's flag package having swallowed the
		// NEXT flag's name as THIS flag's value, rather than that next flag ever being parsed as a
		// flag at all. Checked here, inside fs.Visit itself, rather than in a second pass, since
		// f.Name/value are already in hand and this must fire before any of this value is used
		// downstream (e.g. -email flowing into the outgoing verification-code request).
		if swallowed, ok := detectSwallowedFlagValue(f.Name, value, registeredFlagNames); ok {
			msg := fmt.Sprintf(
				"-%s's value is itself the name of another flag (%q, which matches -%s) -- almost certainly means -%s never got a real value of its own and instead swallowed -%s off the command line (e.g. an unset/empty shell variable, or a missing value, before the next flag); pass an explicit value or reorder the flags and try again",
				f.Name, value, swallowed, f.Name, swallowed,
			)
			slog.Error(msg, "flag", "-"+f.Name, "swallowedFlagName", "-"+swallowed, "value", value)
			os.Exit(1)
		}
	})

	if *decodeStream != "" {
		if ignored := decodeModeIgnoredFlags(visitedFlags); len(ignored) > 0 {
			slog.Warn("ignoring other flags because -decode-stream is set (no login or network connection happens in this mode)", "ignoredFlags", ignored)
		}
		runDecode(*decodeLabel, *decodeStream)
		return
	}

	// Symmetric to the decode-mode warning just above (for the opposite direction): -decode-label
	// only has any effect as a prefix on -decode-stream's own output (see runDecode /
	// decodeModeIgnoredFlags' doc comment) -- reaching here already means -decode-stream is unset
	// (the block above returns otherwise), so -decode-label being set at this point is silently a
	// no-op the rest of this file's flags don't rely on either.
	warnIfDecodeLabelIgnored(*decodeStream, *decodeLabel)

	if *noConfig && *configPath != "" {
		slog.Warn("ignoring -config because -no-config is also set")
	}

	var cfg *SessionConfig
	var cfgSource string
	if !*noConfig {
		cfg, cfgSource = loadEffectiveConfig(*configPath)
	}
	var cfgAppVersion, cfgVersionCode, cfgShumeiID string
	var cfgDevice auth.CapturedDevice
	var cfgFeatures map[string]bool
	var cfgDuelPolicy map[string]string
	var cfgShumeiInstall shumei.Install
	var cfgRefreshTok string
	var cfgAccessTokTime, cfgRefreshTokTime int64
	if cfg != nil {
		cfgAppVersion, cfgVersionCode, cfgFeatures, cfgDevice = cfg.AppVersion, cfg.VersionCode, cfg.Features, cfg.Device
		cfgDuelPolicy, cfgShumeiInstall = cfg.DuelPolicy, cfg.ShumeiInstall
		// The config's token times describe the config's own tokens: at.time means nothing for a
		// -cs-at token. The refresh token is taken after the deviceId merge below.
		if !csAtSetExplicitly {
			cfgAccessTokTime = cfg.AccessTokenTime
		}
		slog.Info("loaded session config", "path", cfgSource)
		// Round 33 fix (originally scoped to -cs-ip/-cs-port/-cs-gameuid only; round 34 extends it
		// to -cs-zone/-cs-deviceid/-cs-shumei/-cs-at, the four siblings round 33 missed):
		// explicitly passed but empty/zero used to be silently replaced by the config's value
		// here regardless -- directly contradicting -config's own documented contract ("Explicit
		// -cs-* flags override individual config fields", this file's -config help text and
		// README.md). For -cs-at specifically this also defeated DoCrossServerLogin's own fatal
		// "no access token given" guard (crossserver.go): an operator explicitly clearing -cs-at
		// to force a fresh token would instead silently keep authenticating with the config's
		// stale one, with zero diagnostic either way. Now routed through
		// mergeExplicitOrConfigString/mergeExplicitOrConfigPort (config.go), which skip the
		// config fallback (and report explicitlyEmpty/explicitlyZero for the Warn below) when the
		// flag was explicitly visited but left empty/zero, instead of only checking "is it
		// currently empty" with no memory of how it got that way.
		var ipExplicitlyEmpty, portExplicitlyZero, zoneExplicitlyEmpty, gameUidExplicitlyEmpty bool
		var deviceIDExplicitlyEmpty, shumeiExplicitlyEmpty, atExplicitlyEmpty bool
		*csIP, ipExplicitlyEmpty = mergeExplicitOrConfigString(*csIP, csIPSetExplicitly, cfg.IP)
		if ipExplicitlyEmpty {
			slog.Warn("-cs-ip was explicitly given as empty; not falling back to the session config's ip (pass a non-empty -cs-ip, or omit the flag entirely to use the config's value)")
		}
		*csPort, portExplicitlyZero = mergeExplicitOrConfigPort(*csPort, csPortSetExplicitly, cfg.Port)
		if portExplicitlyZero {
			slog.Warn("-cs-port was explicitly given as 0; not falling back to the session config's port (pass a positive -cs-port, or omit the flag entirely to use the config's value)")
		}
		*csZone, zoneExplicitlyEmpty = mergeExplicitOrConfigString(*csZone, csZoneSetExplicitly, cfg.Zone)
		if zoneExplicitlyEmpty {
			slog.Warn("-cs-zone was explicitly given as empty; not falling back to the session config's zone (pass a non-empty -cs-zone, or omit the flag entirely to use the config's value)")
		}
		*csGameUid, gameUidExplicitlyEmpty = mergeExplicitOrConfigString(*csGameUid, csGameUidSetExplicitly, cfg.GameUid)
		if gameUidExplicitlyEmpty {
			slog.Warn("-cs-gameuid was explicitly given as empty; not falling back to the session config's gameUid (pass a non-empty -cs-gameuid, or omit the flag entirely to use the config's value)")
		}
		*csDeviceID, deviceIDExplicitlyEmpty, cfgRefreshTok, cfgRefreshTokTime = mergeDeviceIDAndRefreshToken(cfg, *csDeviceID, csDeviceIDSetExplicitly)
		if deviceIDExplicitlyEmpty {
			slog.Warn("-cs-deviceid was explicitly given as empty; not falling back to the session config's deviceId (pass a non-empty -cs-deviceid, or omit the flag entirely to use the config's value)")
		}
		cfgShumeiID = configShumeiID(cfg, *csDeviceID)
		*csShumei, shumeiExplicitlyEmpty = mergeExplicitOrConfigString(*csShumei, csShumeiSetExplicitly, cfg.ShumeiBoxId)
		if shumeiExplicitlyEmpty {
			slog.Warn("-cs-shumei was explicitly given as empty; not falling back to the session config's shumeiBoxId (pass a non-empty -cs-shumei, or omit the flag entirely to use the config's value)")
		}
		*csAt, atExplicitlyEmpty = mergeExplicitOrConfigString(*csAt, csAtSetExplicitly, cfg.AccessToken)
		if atExplicitlyEmpty {
			slog.Warn("-cs-at was explicitly given as empty; not falling back to the session config's access token (pass a non-empty -cs-at, or omit the flag entirely to use the config's value)")
		}
		*csIOS = mergeExplicitOrConfigBool(*csIOS, csIOSSetExplicitly, cfg.IOSMode)
	}
	warnIfExplicitConfigPathNotFound(cfg, *configPath, *noConfig)
	// Diamond trips persist next to the loaded session config; without one they stay in memory.
	game.SetTripwirePath(game.TripwireFile(cfgSource))
	game.WarnIfTripwireSet()
	if *listFeatures {
		printFeatures(os.Stdout, cfgFeatures, cfgDuelPolicy)
		return
	}

	// An ip, a refresh token or an access token selects the cross-server reconnect. The access token
	// counts on its own because the game server address is optional: with none given,
	// runCrossServerTest looks it up with GSL getserverlist. A session config's refresh token counts
	// too: with no access token, runCrossServerTest refreshes one first, as the real client does.
	crossServer := *csIP != "" || *csRt != "" || *csAt != "" || cfgRefreshTok != ""

	// Symmetric to the -email/-code-pipe-ignored warnings just below (for the opposite direction):
	// if any -cs-* flag was explicitly set on the command line but the cross-server dispatch branch
	// below won't actually be taken, that flag is otherwise silently discarded and this falls through
	// to the full guest/email login flow instead -- easy to miss (e.g. a -cs-at given an empty value
	// by an unset shell variable) without any warning. Checked here, after config merging, so a
	// config-supplied ip or accessToken correctly counts as "cross-server WILL be taken" and doesn't
	// produce a false warning.
	if !crossServer {
		if ignored := ignoredCrossServerFlags(visitedFlags); len(ignored) > 0 {
			slog.Warn("ignoring -cs-* flags because none of -cs-ip, -cs-rt or -cs-at is set (falling through to the normal guest/email login flow instead of cross-server reconnect)", "ignoredFlags", ignored)
		}
	}

	if crossServer {
		if *email != "" {
			slog.Warn("ignoring -email because -cs-ip/-cs-rt/-cs-at is set (cross-server reconnect doesn't use the email flow)")
			if *server != "" {
				slog.Warn("ignoring -server because -cs-ip/-cs-rt/-cs-at is set (it picks the role an email verification binds)")
			}
		}
		if *codePipe != "" {
			slog.Warn("ignoring -code-pipe because -cs-ip/-cs-rt/-cs-at is set (cross-server reconnect doesn't use the email flow)")
		}
		shumeiDevice, err := shumeiDeviceFromFlags(*csShumeiSSID, *csShumeiBSSID, *csShumeiBoot)
		if err != nil {
			slog.Error("invalid -cs-shumei-* flag", "error", err)
			os.Exit(1)
		}
		appVersion, versionCode := reconnectBuild(cfg != nil, *csIOS, cfgAppVersion, cfgVersionCode)
		o := crossServerTestOpts{
			ip: *csIP, port: *csPort, zone: *csZone, gameUid: *csGameUid,
			deviceID: *csDeviceID, shumeiBoxId: *csShumei, rt: *csRt, at: *csAt,
			iosMode: *csIOS, appVersion: appVersion, versionCode: versionCode, device: cfgDevice, shumeiID: cfgShumeiID,
			features: cfgFeatures, duelPolicy: cfgDuelPolicy, runFeature: *runFeature, runAnyway: *runAnyway,
			interactive: *interactive, handshake: *handshake,
			collect: *collect, listBuildings: *listBuildings, configSavePath: cfgSource,
			shumeiGen: *csShumeiGen, shumeiDevice: shumeiDevice, shumeiInstall: cfgShumeiInstall,
			refreshTok: cfgRefreshTok, accessTokTime: cfgAccessTokTime, refreshTokTime: cfgRefreshTokTime,
			ipExplicit: csIPSetExplicitly, portExplicit: csPortSetExplicitly,
			zoneExplicit: csZoneSetExplicitly, gameUidExplicit: csGameUidSetExplicitly,
			atExplicit: csAtSetExplicitly, interactiveExplicit: interactiveSetExplicitly,
		}
		if err := o.shumeiInstall.Validate(); err != nil && o.mintsShumeiBoxID() {
			slog.Error("invalid shumeiInstall in the session config", "path", cfgSource, "error", err)
			os.Exit(1)
		}
		runCrossServerTest(o)
		return
	}

	result, err := auth.Login(auth.LoginOptions{
		Email: *email, CodePipe: *codePipe, Handshake: *handshake, Server: *server,
		IOSMode: *csIOS, AppVersion: cfgAppVersion, VersionCode: cfgVersionCode,
	})
	if err != nil {
		exitLoginFailed(err)
	}
	conn := result.Conn
	defer func() { _ = conn.Close() }()

	buildings := result.Buildings
	visitors := result.Visitors
	if len(buildings) == 0 {
		// Login() itself already made its one attempt at the `init` push --
		// see the comment above maxLoginAttempts in login.go for why that's
		// kept at a single attempt rather than a retry loop. This is just one
		// last chance to catch a late `init` before giving up entirely.
		slog.Info("fetching building list (push.init.build)")
		fbBuildings, fbVisitors, fbErr := game.FetchBuildings(conn, 12*time.Second)
		buildings = fbBuildings
		// Login()'s own init-push parse (ParseInitBuildings/ParseInitVisitors, buildings.go/
		// visitors.go) can populate a non-empty visitors slice even when building_new comes back
		// empty/malformed -- both are parsed from the very same bootstrap init push, but are
		// otherwise independent fields. That bootstrap init push fires once per session, so this
		// fallback FetchBuildings call has no second init push left to observe: it will most
		// likely time out and return visitors=nil. Only let its result replace visitors when
		// Login() didn't already obtain a real, non-empty one -- an unconditional overwrite here
		// would silently discard already-known visitors before CollectAll ever runs (round 26).
		if len(visitors) == 0 {
			visitors = fbVisitors
		}
		if fbErr != nil {
			slog.Error("fetch buildings failed", "error", fbErr)
			exitIfSessionEnded(fbErr, conn)
			// See shouldAbortBeforeInteractive's own doc comment: this call site is reached over
			// a connection Login() itself already established and used successfully, so a
			// FetchBuildings failure here that isn't evidence of a genuinely dead connection
			// (e.g. a decode/parse failure on one bad frame, not wrapped in a net.Error) must not
			// silently discard an explicit -interactive request -- the exact same bug class
			// round 25 closed for CollectAll's two call sites, applied here too (round 26).
			if shouldAbortBeforeInteractive(fbErr, *interactive != "") {
				// Round-40 fix: os.Exit does not run deferred functions, so the `defer
				// conn.Close()` registered above never ran on this exit path (nor the sibling
				// one below) -- a textbook os.Exit-skips-defers gap, harmless today only because
				// GameConn.Close() happens to do nothing a process exit doesn't already
				// accomplish, but latent: it would silently stop applying the moment Close()
				// gains any real cleanup (a flush, a graceful FIN, a notification). Close
				// explicitly before exiting instead of relying on the now-unreachable defer.
				_ = conn.Close()
				os.Exit(1)
			}
		}
	}
	slog.Info("got buildings", "count", len(buildings))
	if result.GotInit || len(buildings) > 0 {
		sendCheckDeviceChange(conn)
	}

	if *listBuildings || !*collect {
		game.PrintBuildings(buildings)
	}

	if *collect {
		slog.Info("collecting resources")
		if err := game.CollectAll(conn, buildings, visitors); err != nil {
			slog.Error("collect run had failures", "error", err)
			exitIfSessionEnded(err, conn)
			if shouldAbortBeforeInteractive(err, *interactive != "") {
				// See the identical round-40 fix's doc comment on the sibling os.Exit(1) above.
				_ = conn.Close()
				os.Exit(1)
			}
		}
	}

	warnIfInteractiveExplicitlyEmpty(interactiveSetExplicitly, *interactive)
	if *interactive != "" {
		RunInteractive(conn, *interactive) // blocks forever
	}

	slog.Info("client exiting")
}

// accessTokenStale reports whether the real client would refresh before logging in
// (gsl.ChooseOpt's opt=refresh row): a refresh token and a gameUid are held, and the access token
// is missing or its at.time is 30 days old.
func accessTokenStale(gameUid, accessTok string, accessTokTime int64, refreshTok string) bool {
	return gsl.ChooseOpt(gsl.OptState{GameUid: gameUid, AccessTok: accessTok, AccessTokTime: accessTokTime, RefreshTok: refreshTok}, time.Now()).Opt == "refresh"
}

// reconnectBuild is the build a cross-server reconnect claims. A session config that names no
// appVersion/versionCode was made, and its token issued, under the builds the defaults named before
// they moved to 1.0.370 (auth.LegacyConfigBuild), so a reconnect from one keeps claiming those, with
// a Warn to add the fields: a token is bound to its build. A config that names a build, and a
// reconnect from bare flags, claim what they name or the current defaults.
func reconnectBuild(fromConfig, iosMode bool, appVersion, versionCode string) (string, string) {
	if !fromConfig || appVersion != "" || versionCode != "" {
		return appVersion, versionCode
	}
	appVersion, versionCode = auth.LegacyConfigBuild(iosMode)
	slog.Warn("the session config names no appVersion/versionCode; claiming the build such configs always have, not the current release. "+
		"Add the build the token was issued under to the config (cmd/pcap -session-out records it)",
		"appVersion", appVersion, "versionCode", versionCode, "iosMode", iosMode)
	return appVersion, versionCode
}

// exitLoginFailed logs a failed auth.Login and exits: 3 for a terminal server push
// (ErrSessionEnded; 2 when it removed this device, ErrDeviceRemoved), 5 for a forced update
// (gsl.ErrForcedUpdate), 4 for a blocked account, role, device or IP (ErrAccountBlocked), 2 for
// any other confirmed server-side auth rejection (ErrAuthRejected, or GSL 211/212), 1 for
// anything else (a season-window refusal, E015/E016, included).
func exitLoginFailed(err error) {
	slog.Error("login failed", "error", err)
	exitIfSessionEnded(err, nil)
	exitIfForcedUpdate(err, nil)
	exitIfAccountBlocked(err)
	exitIfReauthNeeded(err)
	// Exit code 2 (rather than the generic 1) specifically marks a
	// confirmed server-side auth rejection (ErrAuthRejected) -- the
	// class of failure the README documents as needing a fresh
	// capture, not a transient retry -- so a cron wrapper can
	// distinguish it without parsing the JSON log body. A network/
	// dial/local-I/O failure that never reached that point is just a
	// generic failure (1): it may well clear up on its own.
	if errors.Is(err, session.ErrAuthRejected) {
		os.Exit(2)
	}
	os.Exit(1)
}

// bindOwnDevice runs the -email verification for -own-device-session, so one run binds this
// device to the account (and, with server, to that role) and writes its session config. A device
// that already holds a loginKey is bound already: Login would take the opt=login fast path and
// skip the email, so it is left alone and the caller trades that loginKey instead. Exits on failure.
func bindOwnDevice(email, codePipe, server string, handshake, iosMode bool) {
	ident, err := auth.LoadOrCreateDeviceIdentity(iosMode)
	if err != nil {
		slog.Error("load device identity failed", "error", err)
		os.Exit(1)
	}
	if ident.LoginKey != "" {
		slog.Warn("ignoring -email and -server: this device is already bound (a loginKey is on file); trading that loginKey for its bound role instead. Use a fresh LASTWAR_STATE_DIR to bind a new device", "serverGiven", server != "")
		return
	}
	if ident.Username != "" || ident.GameUid != "" {
		// Live on 2026-10-13, a device's second guest Login (after a bind that failed at the code)
		// got E011: the Login with the access token GSL opt=new returned for it was refused.
		slog.Warn("this device already logged in as a guest; a second guest Login has been rejected with E011. If this run fails at the Login, bind from a fresh LASTWAR_STATE_DIR")
	}
	result, err := auth.Login(auth.LoginOptions{Email: email, CodePipe: codePipe, Handshake: handshake, Server: server, IOSMode: iosMode})
	if err != nil {
		exitLoginFailed(err)
	}
	_ = result.Conn.Close()
	slog.Info("device bound by email verification; trading its loginKey for its own token pair")
}

// exitIfReauthNeeded exits with code 2 when err carries GSL code 211 or 212
// (gsl.ErrReauthNeeded): the server no longer accepts this device's at/rt/loginKey, so retrying
// cannot help. Code 2 is the README's "session is stale" exit code for cron wrappers.
func exitIfReauthNeeded(err error) {
	if !errors.Is(err, gsl.ErrReauthNeeded) {
		return
	}
	slog.Error("re-auth needed: GSL rejected this device's credentials (code 211/212). " +
		"Run the -email verification flow again, or recapture the real app's session (README, \"Recognizing an expired token\")")
	os.Exit(2)
}

// sendCheckDeviceChange sends check.device.change once after init, as every real session does
// (auth.SendCheckDeviceChange). Its reply is informational, so a failure is only logged.
func sendCheckDeviceChange(conn *session.GameConn) {
	if err := auth.SendCheckDeviceChange(conn); err != nil {
		slog.Warn("check.device.change failed; continuing", "error", err)
	}
}

// shouldAbortBeforeInteractive decides, at the two -collect call sites (main() and
// runCrossServerTest) AND, since round 26, the two sibling FetchBuildings fallback call sites
// right above each of those (main()'s zero-buildings fallback, and runCrossServerTest's own
// unconditional post-login FetchBuildings call), whether a non-nil error there should os.Exit(1)
// right there or fall through to the "if -interactive is set, stay connected" check a few lines
// later.
//
// CollectAll's own doc comment (see buildings.go) is explicit that it issues one independent
// request per fixed action plus one per collectible building, and a sendAndWait net.Error with
// Timeout()==true on any one of them is "a normal, expected timeout on one action's response, not
// evidence the connection is dead" -- not proof the connection, or the rest of the collect run,
// is actually broken. Before round 25's fix, both -collect call sites treated every non-nil
// CollectAll error identically to a genuinely dead connection: os.Exit(1) before ever reaching the
// -interactive check below. An operator who explicitly passed -interactive alongside -collect --
// intending to stay connected afterward regardless of whether every single collect action
// succeeded -- had that explicit request silently discarded on what, given how many independent
// requests one collect run issues, is not a rare edge case.
//
// Round 26 found the identical bug class one function up, at both FetchBuildings call sites: a
// plain decode/parse error (e.g. packet.go's "zlib inflated output exceeds", never wrapped in a
// net.Error) on one bad frame, over an otherwise still-healthy connection, used to unconditionally
// os.Exit(1) there too -- discarding an explicit -interactive request even though RunInteractive
// only needs the conn (not buildings/visitors) to proceed. Reusing this same function, rather than
// inventing a second, near-identical one, keeps both pairs of call sites' notion of "genuinely
// fatal" identical.
//
// Round 43 note: packet.go's "frame body too large"/"uncompressed length too large" guards (the
// original round-26 example here) are NO LONGER an example of this non-fatal case -- they're now
// wrapped in sfs.DeadConnError (a genuine net.Error with Timeout()==false), since round 43 found they
// fire before the declared body bytes are drained, leaving the reader desynced if a peer actually
// sends them. containsNonTimeoutNetError now correctly treats that case as fatal below. The zlib
// decompressed-size guard remains the accurate example: it fires only after the full declared body
// has already been consumed, so the stream stays synchronized regardless of the error.
//
// containsNonTimeoutNetError(err) (buildings.go) is CollectAll's own internal test for "genuinely
// fatal": a real net.Error with Timeout()==false anywhere in err's tree, as opposed to an ordinary
// per-item benign timeout or a plain decoded business-logic failure. Reusing it here keeps this
// function's notion of "fatal" identical to CollectAll's own, rather than inventing a second,
// possibly-divergent classification.
//
//   - err == nil: nothing to abort for.
//   - containsNonTimeoutNetError(err) == true: the connection is genuinely dead. Abort
//     unconditionally -- interactive mode against a definitely-dead connection would be useless
//     regardless of what was requested, so existing os.Exit(1) behavior is preserved as-is.
//   - err != nil but containsNonTimeoutNetError(err) == false (ordinary business-logic/benign-
//     timeout failures only): if -interactive was explicitly requested, do NOT abort -- let the
//     operator's explicit request to stay connected actually take effect (the collect failures
//     were already logged by the caller before this is consulted, so they remain visible, just not
//     fatal). If -interactive was NOT requested, preserve the existing os.Exit(1) behavior
//     unchanged -- this fix is specifically about not discarding an explicit -interactive request,
//     not about softening the -collect-only case.
//
// Taking err and interactiveRequested as plain arguments (rather than being inlined at either call
// site) is what makes the actual decision unit-testable across representative error shapes without
// needing a live CollectAll run against a fake server at both call sites.
func shouldAbortBeforeInteractive(err error, interactiveRequested bool) bool {
	if err == nil {
		return false
	}
	if session.ContainsNonTimeoutNetError(err) {
		return true
	}
	return !interactiveRequested
}

// exitCodeSessionEnded is the exit code for a run the server ended with a terminal push
// (session.ErrSessionEnded): kicked by a login elsewhere, a maintenance stop, or init.error. It is
// distinct from 1 (generic) and 2 (stale session) so a cron wrapper can tell "do not retry before
// the next scheduled run" apart from both without parsing the log.
const exitCodeSessionEnded = 3

// exitCodeAccountBlocked is the exit code for a Login the server refused because of the account,
// role, device or IP (session.ErrAccountBlocked): a ban, a blacklist or a deletion state. It is
// distinct from 2 because a fresh capture or a token refresh can't fix it, so a cron wrapper
// should stop the scheduled runs.
const exitCodeAccountBlocked = 4

// exitCodeForcedUpdate is the exit code for a run the server stopped with a forced update
// (gsl.ErrForcedUpdate: updateType 2 from check-version or a Login reply). The real client loads
// nothing until the app is updated, so this run makes no GSL call or Login after it. It is distinct
// from 1-4 so a cron wrapper can alert "move appVersion/versionCode to the current release" without
// parsing the log.
const exitCodeForcedUpdate = 5

// exitCodeDeviceRemoved is the exit code for a run whose device the account removed
// (session.ErrDeviceRemoved: push.account.device.del naming this session's deviceId,
// PushAccountDeviceDelMessage.lua:8-25). It is 2, the "session is stale" code, not 3: the next
// scheduled run can't log this device in again until it is bound again or recaptured (1.0.370
// audit B66).
const exitCodeDeviceRemoved = 2

// exitIfForcedUpdate exits with exitCodeForcedUpdate when err carries gsl.ErrForcedUpdate, and
// returns otherwise. conn may be nil.
func exitIfForcedUpdate(err error, conn *session.GameConn) {
	if !errors.Is(err, gsl.ErrForcedUpdate) {
		return
	}
	slog.Error("the server demands a forced update of the build this run claims; the real client stops here. "+
		"Move the session config's appVersion/versionCode to the current release (recapture with cmd/pcap -session-out), "+
		"or update the built-in defaults",
		"error", err, "exitCode", exitCodeForcedUpdate)
	if conn != nil {
		_ = conn.Close()
	}
	os.Exit(exitCodeForcedUpdate)
}

// exitIfAccountBlocked exits with exitCodeAccountBlocked when err carries
// session.ErrAccountBlocked, and returns otherwise. The caller has already logged err, which
// carries the code and, for a ban, whether it is permanent and its reason.
func exitIfAccountBlocked(err error) {
	if !errors.Is(err, session.ErrAccountBlocked) {
		return
	}
	slog.Error("the server refused this account, role, device or IP (the error above names the ban, blacklist or deletion state); "+
		"a fresh capture or a token refresh can't fix it. Stop the scheduled runs until it is resolved; "+
		"for a ban or a deletion, the real app on this account shows why",
		"exitCode", exitCodeAccountBlocked)
	os.Exit(exitCodeAccountBlocked)
}

// exitIfSessionEnded exits with exitCodeSessionEnded when err carries session.ErrSessionEnded,
// and returns otherwise. The real client never reconnects after these pushes, so this exits even
// when -interactive was requested. conn may be nil (a failed login has none to close). A push
// that removed this device from the account (session.ErrDeviceRemoved, which wraps
// ErrSessionEnded) exits with exitCodeDeviceRemoved instead.
func exitIfSessionEnded(err error, conn *session.GameConn) {
	if !errors.Is(err, session.ErrSessionEnded) {
		return
	}
	if errors.Is(err, session.ErrDeviceRemoved) {
		slog.Error("this device was removed from the account (push.account.device.del); the session is gone for good. "+
			"Bind the device again (the -email flow, then -own-device-session) or recapture the real app's session",
			"error", err, "exitCode", exitCodeDeviceRemoved)
		if conn != nil {
			_ = conn.Close()
		}
		os.Exit(exitCodeDeviceRemoved)
	}
	slog.Error("the server ended this session; exiting without reconnecting, the next scheduled run starts a fresh one",
		"error", err, "exitCode", exitCodeSessionEnded)
	if conn != nil {
		_ = conn.Close()
	}
	os.Exit(exitCodeSessionEnded)
}

// decodeModeIgnoredFlags returns which of the given visited (explicitly set on the command line)
// flag names are dead weight in -decode-stream mode. -decode-label is honored there (it labels
// that mode's own output), and -log-level is honored in every mode (it configures slog before any
// of this runs) -- every other explicitly-set flag, including -decode-stream itself, is ignored,
// since -decode-stream mode never logs in, connects, or touches a session config at all. Taking the
// already-visited names as a plain slice (rather than calling flag.FlagSet.Visit itself) is what
// makes this testable without spawning a subprocess or building a real FlagSet.
func decodeModeIgnoredFlags(visited []string) []string {
	var ignored []string
	for _, name := range visited {
		if name != "decode-stream" && name != "decode-label" && name != "log-level" {
			ignored = append(ignored, name)
		}
	}
	return ignored
}

// warnIfDecodeLabelIgnored logs a warning if -decode-label was explicitly given a non-empty value
// but -decode-stream was not set -- -decode-label only has any effect as a prefix on
// -decode-stream's own output (see decodeModeIgnoredFlags' doc comment), so outside that mode it's
// silently a no-op that was otherwise never flagged, unlike every other no-op-flag-combination case
// this file warns about. Taking decodeStream/decodeLabel as plain arguments (rather than being
// inlined at the call site in main()) is what makes this testable via slog output capture, without
// building a real FlagSet or invoking main() as a subprocess.
func warnIfDecodeLabelIgnored(decodeStream, decodeLabel string) {
	if decodeStream == "" && decodeLabel != "" {
		slog.Warn("ignoring -decode-label because -decode-stream is not set")
	}
}

// warnIfExplicitConfigPathNotFound logs a warning when an explicit -config path was given but
// loadEffectiveConfig came back with nothing to load there (cfg == nil) -- config.go's own
// loadEffectiveConfig returns (nil, "") on os.IsNotExist(err) identically for both an explicit
// -config path and the auto-derived default path (deliberately -- see its doc comment: a first run
// with no config yet is a normal, expected case for the default path), so main() itself has to be
// the one to tell those two situations apart and only warn about the explicit one. An operator
// running unattended (cron, etc.) with a typo'd or moved -config path would otherwise get zero
// diagnostic: the run just silently degrades into an unrelated guest-identity flow.
//
// Deliberately not fatal/os.Exit: this could still be a legitimate "not created yet" first run
// (e.g. a fresh deploy pointing -config at a path a prior step hasn't written yet), so a WARN visible
// even at the default log level is the right bar -- giving visibility without forcing a behavior
// change for what may be intentional.
//
// noConfig is passed separately (rather than relying on cfg alone) because main() only calls
// loadEffectiveConfig at all when -no-config is NOT set -- with -no-config set, cfg is nil for a
// completely different, already-warned-about reason (see the "ignoring -config because -no-config is
// also set" warning above this call site), not because the explicit path was missing; this must not
// double-warn or misattribute that case.
//
// Taking cfg/configPath/noConfig as plain arguments (rather than being inlined at the call site in
// main()) is what makes this testable via slog output capture, matching warnIfDecodeLabelIgnored's
// own pattern just above.
func warnIfExplicitConfigPathNotFound(cfg *SessionConfig, configPath string, noConfig bool) {
	if cfg == nil && configPath != "" && !noConfig {
		slog.Warn("explicit -config path not found; continuing without it", "path", configPath)
	}
}

// warnIfInteractiveExplicitlyEmpty logs a warning when -interactive was explicitly passed on the
// command line (per explicit, populated via the same fs.Visit-based visitedFlags mechanism this
// file already uses for -cs-ip/-cs-port/-cs-zone/-cs-gameuid/-cs-at -- see interactiveSetExplicitly
// in main() and crossServerTestOpts' interactiveExplicit field) but ended up with an empty value --
// e.g. a cron/automation wrapper passing -interactive "$CONTROL_PIPE" with an unset/empty
// $CONTROL_PIPE. Before this fix, that silently behaved exactly as if -interactive were never
// passed at all, with zero diagnostic -- unlike every sibling -cs-* flag, which already
// warns/errors clearly on this exact "given but empty" shape (see e.g. the -cs-ip/-cs-gameuid
// checks in runCrossServerTest).
//
// Deliberately not fatal: an empty -interactive value degrades to the existing, entirely
// legitimate "don't enter interactive mode" behavior (unlike an empty -cs-ip/-cs-gameuid, which
// leaves the connection unusable and is treated as fatal), so a WARN that names the mistake is the
// right bar here -- not an os.Exit that would abort an otherwise-successful run over what only
// affects this one optional feature.
//
// Applies identically at both -interactive call sites (main()'s own check, right before its
// RunInteractive call, and runCrossServerTest's o.interactive check). Taking explicit/interactive
// as plain arguments (rather than being inlined at either call site) is what makes this testable
// via slog output capture, matching this file's established warnIfDecodeLabelIgnored/
// warnIfExplicitConfigPathNotFound pattern.
func warnIfInteractiveExplicitlyEmpty(explicit bool, interactive string) {
	if explicit && interactive == "" {
		slog.Warn("-interactive was given but empty -- not entering interactive mode (pass a non-empty control FIFO path, e.g. -interactive /path/to/pipe)")
	}
}

// stringFlagSwallowGuardNames is the set of fs.String-declared flags (main.go) where a value that
// itself looks like another registered flag's name is treated as a near-certain accidental-
// flag-adjacency mistake by detectSwallowedFlagValue below, rather than a legitimate value. Every
// flag listed here is a plain identifier, path, zone code, or opaque token that never legitimately
// starts with '-' in real use (an email address, a raw device id, an access/refresh token, a
// filesystem path) -- so a leading-dash value is already suspicious for these specifically, unlike
// e.g. the fs.Int -cs-port flag, whose value could theoretically be a negative number starting
// with '-' (and which doesn't need this guard anyway: a swallowed flag name there fails to parse
// as an int and is already caught by fs.Parse's own error path -- see TestMainFlagParseExitCodes'
// "malformed flag value" case). Kept as a package-level map (rather than inlined in
// detectSwallowedFlagValue) so it reads as a deliberate, reviewable scoping decision, matching this
// file's existing crossServerFlagNames convention just below.
var stringFlagSwallowGuardNames = map[string]bool{
	"email": true, "code-pipe": true, "interactive": true,
	"cs-ip": true, "cs-zone": true, "cs-gameuid": true, "cs-deviceid": true,
	"cs-shumei": true, "cs-shumei-ssid": true, "cs-shumei-bssid": true, "cs-shumei-boot": true,
	"cs-rt": true, "cs-at": true,
	"config": true, "decode-stream": true, "decode-label": true, "log-level": true,
	"own-device-session": true, "run": true, "server": true,
}

// detectSwallowedFlagValue is the pure decision at the heart of round 25's Fix 1 (the MAJOR
// finding): whether an explicitly-visited flag's own value is itself the name of another flag
// actually registered on the FlagSet, once any leading dash(es) are stripped from that value.
//
// This is standard Go flag package behavior: flag.FlagSet.Parse's internal parseOne
// unconditionally consumes the very next token as the value for any non-bool flag, with zero check
// for whether that token looks like a registered flag name. So e.g. "-email -collect" parses to
// email="-collect", collect=false (never visited at all -- its token was consumed as -email's
// value, not parsed as a flag), with fs.Parse itself returning a nil error and fs.NArg()==0 (so the
// existing stray-positional-argument check, round 21, can't catch this either -- there's nothing
// left over in fs.Args()). A realistic real-world trigger: `-email "$EMAIL" -collect` with an
// unset/empty, unquoted $EMAIL shell variable. Left unguarded, -email's swallowed garbage value
// flows straight into login.go's outgoing verification-code request, where it's likely to be
// server-rejected -- surfacing as a misleading exit-code-2 auth rejection instead of the simple
// flag-ordering/quoting mistake it actually is.
//
// Scoped to stringFlagSwallowGuardNames (not every flag on the FlagSet) so a flag whose value could
// legitimately start with '-' is never blanket-rejected -- see that map's own doc comment. Within
// that scope, only an EXACT match against another flag's real, registered name counts: a
// dash-prefixed value that merely looks flag-like but matches nothing registered (e.g. a typo, or
// a value that coincidentally starts with '-') is left alone, since that's not the specific,
// near-certain mistake this guards against.
//
// Taking name/value/registeredFlagNames as plain arguments (rather than a *flag.FlagSet, or being
// inlined at the fs.Visit call site in main()) is what makes this testable without building a real
// FlagSet, matching this file's established pattern for extracting flag-parsing decisions (e.g.
// decodeModeIgnoredFlags, serverListOverrideFlags) into pure, directly-testable functions.
func detectSwallowedFlagValue(name, value string, registeredFlagNames map[string]bool) (swallowedFlagName string, ok bool) {
	if !stringFlagSwallowGuardNames[name] {
		return "", false
	}
	candidate := strings.TrimLeft(value, "-")
	if candidate == "" || candidate == value {
		// candidate == value: TrimLeft found no leading '-' to strip at all -- the ordinary case
		// (e.g. a real email address). candidate == "": value was made up entirely of dashes (e.g.
		// "-" or "--", a common "read from stdin" convention elsewhere) -- nothing left to match
		// against a flag name either way. Both are "not a swallowed flag name," just for different
		// reasons.
		return "", false
	}
	if !registeredFlagNames[candidate] {
		return "", false
	}
	return candidate, true
}

// crossServerFlagNames are the -cs-* flags whose only effect is on the cross-server reconnect path
// dispatched from -cs-ip/-cs-rt/-cs-at (see runCrossServerTest) -- -cs-ip and -cs-rt themselves are
// excluded since those two are what GATE that path, not flags merely consumed once it's taken.
// -cs-at gates it too but stays listed: given an empty value, it gates nothing and is ignored.
// -cs-ios is excluded too: the guest/email login and -own-device-session read it, so it is not
// discarded when this run is not a reconnect. Kept as a package-level map (rather than inlined in
// ignoredCrossServerFlags) so a test can cross-check it against the FlagSet's actual -cs-*
// declarations and catch the two ways it can drift: a new -cs-* flag added to the FlagSet but
// forgotten here, or a stale name left here after a flag is renamed/removed.
var crossServerFlagNames = map[string]bool{
	"cs-at":           true,
	"cs-port":         true,
	"cs-zone":         true,
	"cs-gameuid":      true,
	"cs-deviceid":     true,
	"cs-shumei":       true,
	"cs-shumei-gen":   true,
	"cs-shumei-ssid":  true,
	"cs-shumei-bssid": true,
	"cs-shumei-boot":  true,
}

// shumeiDeviceFromFlags builds the shumei.Device that -cs-shumei-ssid, -cs-shumei-bssid and
// -cs-shumei-boot describe. Empty flags leave their fields zero, so shumei.BoxID uses the host's
// boot time and reports no Wi-Fi. The BSSID is normalized to the lowercase colon form Android's
// getBSSID() returns.
func shumeiDeviceFromFlags(ssid, bssid, boot string) (shumei.Device, error) {
	var d shumei.Device
	if boot != "" {
		t, err := time.Parse(time.RFC3339, boot)
		if err != nil {
			return d, fmt.Errorf("-cs-shumei-boot %q is not an RFC 3339 time: %w", boot, err)
		}
		if !t.Before(time.Now()) {
			return d, fmt.Errorf("-cs-shumei-boot %q is not in the past", boot)
		}
		d.BootTime = t
	}
	if len(ssid) > 32 {
		return d, fmt.Errorf("-cs-shumei-ssid is %d bytes, longer than a Wi-Fi SSID's 32", len(ssid))
	}
	if bssid != "" {
		mac, err := net.ParseMAC(bssid)
		if err != nil || len(mac) != 6 {
			return d, fmt.Errorf("-cs-shumei-bssid %q is not a 6-byte MAC address", bssid)
		}
		bssid = mac.String()
	}
	if ssid != "" || bssid != "" {
		d.WiFi = &shumei.WiFi{SSID: ssid, BSSID: bssid}
	}
	return d, nil
}

// registerShumeiDevice is shumei.Register, a variable so a test can see the device a run
// registers: the device data is encrypted to ShuMei's key, so the request doesn't show it.
var registerShumeiDevice = shumei.Register

// mintShumeiBoxID registers this session's phone with ShuMei and returns its box ID and the install
// values as the registration leaves them. It fills any install value the session config left out
// and, given a config path, writes the install back there whenever this call changed it, so the
// next run reports the same phone. An install made for another deviceId is a different phone: this
// run registers a fresh one instead, and saving it is refused while the config holds the other
// deviceId. A failed registration returns "" -- not fatal, since the server accepts an empty
// shumeiBoxId -- and still keeps the values it filled.
//
// installTime is the app install time the Login reports (the Android install's: ta #install_time,
// which the afuid's first launch follows). An install without a firstInstallTime takes it as its
// a125 fit, so the fingerprint and the Login describe one install (1.0.370 audit B31, B95); one
// that already has a time keeps it, since ShuMei has seen it.
func mintShumeiBoxID(client shumei.Client, deviceID string, dev shumei.Device, install shumei.Install, installTime time.Time, configPath string) (string, shumei.Install) {
	changed := install.DeviceID != deviceID
	install, ok := install.For(deviceID)
	if !ok {
		slog.Warn("the session config's shumeiInstall belongs to a different deviceId than this run's (a -cs-deviceid override, or a deviceId that changed); registering a fresh install for this one")
		install = shumei.Install{DeviceID: deviceID}
	}
	// A pasted lastUpdateTime before the Login's install time would make the pair invalid; Fill
	// then picks a firstInstallTime no later than it.
	if install.FirstInstallTime.IsZero() && !installTime.IsZero() &&
		(install.LastUpdateTime.IsZero() || !install.LastUpdateTime.Before(installTime)) {
		install.FirstInstallTime, changed = installTime.Truncate(time.Millisecond), true
	}
	install, filled := install.Fill(time.Now())
	changed = changed || filled
	dev.Install = install
	boxID, next, err := registerShumeiDevice(client, deviceID, dev)
	// Register is one start of the SDK: it counts the start and the collection (a4, a130, a127)
	// and caches the cloud config whether or not the upload worked, and records the box ID when
	// it did, so its install is kept either way (1.0.370 audit B28, B93).
	changed = changed || next != install
	install = next
	if err != nil {
		slog.Warn("shumei boxId generation failed; continuing with an empty shumeiBoxId (the server accepts it)", "error", err, "deviceIdLen", len(deviceID))
		boxID = ""
	} else {
		slog.Info("generated shumeiBoxId via ShuMei deviceprofile/v4", "shumeiBoxIdLen", len(boxID))
	}
	switch {
	case !changed:
	case configPath == "":
		slog.Warn("no session config to keep this phone's ShuMei install values in, so every run reports a new phone under the same deviceId (pass -config, or drop -no-config)")
	default:
		switch err := saveShumeiInstall(configPath, install); {
		case errors.Is(err, errOtherDeviceID):
			slog.Warn("not saving the ShuMei install values: the session config belongs to a different deviceId than this run's (its deviceId, or without one, its saved install's)", "path", configPath)
		case err != nil:
			slog.Warn("failed to save the ShuMei install values to the session config", "path", configPath, "error", err)
		default:
			slog.Info("saved the ShuMei install values to the session config", "path", configPath)
		}
	}
	return boxID, install
}

// ignoredCrossServerFlags returns which of the given visited (explicitly set on the command line)
// flag names are -cs-* flags that get silently discarded when none of -cs-ip, -cs-rt or -cs-at is set --
// see the call site in main() for why that combination falls through to the plain guest/email login
// flow instead of cross-server reconnect.
func ignoredCrossServerFlags(visited []string) []string {
	var ignored []string
	for _, name := range visited {
		if crossServerFlagNames[name] {
			ignored = append(ignored, name)
		}
	}
	return ignored
}

// refreshHasUsableData reports whether a GSL opt=refresh response gives runCrossServerTest anything
// to act on: either a fresh access token (At) or at least one server list entry. A response with
// neither is not actionable -- see the call site in runCrossServerTest for why that case fails
// clearly there instead of silently falling through to stale in-scope values. Taking the already-
// decoded *gsl.LoginServerListRespon (rather than being inlined at the call site) is what makes this
// testable without a live GSL round-trip.
func refreshHasUsableData(lsr *gsl.LoginServerListRespon) bool {
	return lsr.At != nil || len(lsr.ServerList) > 0
}

// serverListOverrideFlags reports which of "cs-ip", "cs-port", "cs-zone", "cs-gameuid" (in that
// order) were both actually typed on the command line -- per ipExplicit/portExplicit/
// zoneExplicit/gameUidExplicit, see crossServerTestOpts' doc comment -- AND carried a real,
// non-zero-value value (ip/port/zone/gameUid respectively) at the time, and are therefore about
// to be silently overridden by a GSL opt=refresh response's non-empty ServerList. A nil result
// means none of the four qualify (e.g. a fresh cron run with no prior overrides, where ip/port/
// zone/gameUid started from either their zero value or a loaded session config), which the call
// site uses to keep its existing plain INFO-level "server selected" log instead of escalating to
// WARN -- only a real override of an operator-supplied value escalates.
//
// Both conditions are required, exactly like the neighboring "ignoring -cs-at" check just above
// this function's call site (`o.at != "" && o.atExplicit`), and for the identical reason: Go's
// flag.Visit fires for a flag whenever it appeared on the command line at all, even if the value
// given equals the flag's own zero-value default (e.g. an operator explicitly passing -cs-ip ""
// from a possibly-unset shell variable, or someone intentionally relying on -cs-rt alone with no
// -cs-ip -- both cases this codebase explicitly supports). Checking *Explicit alone, as this
// function used to, meant such a case would still be reported as "overriding" a flag whose value
// was never actually meaningful, producing a misleading WARN. Taking both the four values and the
// four bools as plain arguments (rather than the whole crossServerTestOpts struct, or being
// inlined at the call site) is what makes this testable without building a real
// crossServerTestOpts/GSL round-trip.
func serverListOverrideFlags(ip string, ipExplicit bool, port int, portExplicit bool, zone string, zoneExplicit bool, gameUid string, gameUidExplicit bool) []string {
	var out []string
	if ipExplicit && ip != "" {
		out = append(out, "cs-ip")
	}
	if portExplicit && port != 0 {
		out = append(out, "cs-port")
	}
	if zoneExplicit && zone != "" {
		out = append(out, "cs-zone")
	}
	if gameUidExplicit && gameUid != "" {
		out = append(out, "cs-gameuid")
	}
	return out
}

// crossServerSaveBackNeeded reports whether runCrossServerTest has anything new to persist back
// to the session config: the FINAL address/zone/access-token/gameUid a cross-server connection
// actually used (newHost/newPort/newZone/newAccessTok/newGameUid, taken from
// CrossServerLoginResult) differing from what was ORIGINALLY on disk/passed on the command line
// (origHost/origPort/origZone/origAccessTok/origGameUid), before any -cs-rt refresh could have
// reassigned those.
//
// Bug fixed here (round 12): runCrossServerTest used to diff against its own ip/port/zone locals
// AFTER a -cs-rt refresh block already reassigned them to the GSL response's values -- so in the
// ordinary case (refresh succeeds, DoCrossServerLogin doesn't ALSO hit an unrelated serverInfo
// redirect of its own), that comparison was always post-refresh-value against post-refresh-value,
// always false, and a freshly obtained -cs-rt access token was silently never persisted. It also
// never compared AccessTok at all, only host/port/zone.
//
// Bug fixed here (round 13): the same class of bug applied to GameUid -- it was never compared
// either, so a -cs-rt refresh that changed ONLY GameUid (leaving host/port/zone/accessTok
// unchanged) was silently never persisted.
//
// Bug fixed here (round 26, widened 2026-10-04): newHost counts as unchanged when it is ANY member
// of origHost's pipe-delimited list. -cs-ip/session-config's ip value legitimately supports a
// pipe-delimited multi-host fallback list (e.g. "host-a|host-b", documented in -cs-ip's own help
// text), and DoCrossServerLogin dials those hosts in order until one connects -- but newHost here
// is always the single host it actually connected to, parsed from the dialed address via
// net.SplitHostPort. Comparing that against the raw pipe-delimited origHost meant a clean
// connection with NO redirect and no other change still spuriously reported "save needed",
// permanently collapsing the operator's configured multi-host resilience list down to one host in
// the persisted session config on the very first run. (Round 26 compared against origHost's first
// entry only; a dial that fell back to a later entry would have collapsed the list the same way.)
//
// Taking every value as a plain argument (rather than closing over runCrossServerTest's locals)
// is what makes all of these mistakes structurally impossible to reintroduce silently, and what
// makes this testable without spinning up fake GSL/game servers.
func crossServerSaveBackNeeded(newHost string, newPort int, newZone, newAccessTok, newGameUid, origHost string, origPort int, origZone, origAccessTok, origGameUid string) bool {
	return !slices.Contains(strings.Split(origHost, "|"), newHost) || newPort != origPort || newZone != origZone || newAccessTok != origAccessTok || newGameUid != origGameUid
}

// connectFailed reports whether a DoCrossServerLogin error means the game server could not be
// reached or never answered the Login: a dial that failed on every gateway, a dropped connection,
// a Login with no reply. That is what a stale address looks like (the account's zone APSn moved
// from port 17000+n to 10000+n in August 2026, and the Login just went unanswered). A server that
// answered, with an auth rejection or a session-ending push, is not: another address can't fix
// it, and a token problem must not trigger a GSL call.
func connectFailed(err error) bool {
	if errors.Is(err, session.ErrAuthRejected) || errors.Is(err, session.ErrSessionEnded) {
		return false
	}
	var netErr net.Error
	return errors.As(err, &netErr)
}

// sameGameServer reports whether a GSL lookup names the game server that was just tried: the same
// port and zone, and the same gateway hosts in any order.
func sameGameServer(srv auth.GameServer, ip string, port int, zone string) bool {
	if srv.Port != port || srv.Zone != zone {
		return false
	}
	a, b := strings.Split(srv.IP, "|"), strings.Split(ip, "|")
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

// parseLogLevel maps a -log-level flag value to an slog.Level, defaulting to Info for the empty
// string (the flag's own default) and for anything unrecognized. An unrecognized value (e.g. a
// typo) is reported via slog.Warn, not fmt.Fprintf: the placeholder JSON handler main() installs
// as its very first statement (before any flag is even declared, let alone parsed) is already
// slog's live default by the time this function runs, so there's no structural reason to bypass it
// -- doing so would print one stray plain-text line into an otherwise all-JSON log stream, exactly
// the invariant that placeholder handler exists to guarantee. The Warn fires through that
// placeholder handler (Info-level, so a Warn is never filtered) rather than the correctly-leveled
// one this function's own return value goes on to configure a moment later in main() -- fine, since
// this diagnostic is about the flag value itself, not something a -log-level=error run would want
// silenced.
func parseLogLevel(s string) slog.Level {
	switch strings.ToLower(s) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	case "", "info":
		return slog.LevelInfo
	default:
		slog.Warn("unrecognized -log-level value, defaulting to info", "value", s, "validValues", "debug, info, warn (or its alias warning), error")
		return slog.LevelInfo
	}
}

// printVersion prints build/VCS info from the Go toolchain's embedded build metadata (populated
// automatically when built with VCS stamping enabled, the default for "go build" inside a git
// checkout -- no ldflags or build-time flags needed).
func printVersion() {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		fmt.Println("lastwar-client (build info unavailable)")
		return
	}
	revision, dirty := "unknown", ""
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			revision = s.Value
		case "vcs.modified":
			if s.Value == "true" {
				dirty = " (modified)"
			}
		}
	}
	fmt.Printf("lastwar-client %s%s (go %s)\n", revision, dirty, info.GoVersion)
}

type crossServerTestOpts struct {
	ip, zone, gameUid, deviceID, shumeiBoxId, rt, at, interactive string
	appVersion, versionCode                                       string              // session config only; see SessionConfig.AppVersion
	device                                                        auth.CapturedDevice // session config only; see SessionConfig.Device
	shumeiID                                                      string              // session config only, for its own device; see SessionConfig.ShumeiID
	features                                                      map[string]bool     // session config only; see SessionConfig.Features
	duelPolicy                                                    map[string]string   // session config only; see SessionConfig.DuelPolicy
	runFeature                                                    string              // -run: run just this feature, then exit
	runAnyway                                                     bool                // -run-anyway
	port                                                          int
	handshake, iosMode, collect, listBuildings, shumeiGen         bool
	shumeiDevice                                                  shumei.Device  // -cs-shumei-ssid/-bssid/-boot, for -cs-shumei-gen
	shumeiInstall                                                 shumei.Install // the session config's shumeiInstall, for -cs-shumei-gen
	configSavePath                                                string         // if non-empty, persist a resolved serverInfo redirect back here (see runCrossServerTest)

	// refreshTok/accessTokTime/refreshTokTime are the session config's refreshToken and token times
	// (session config only, unlike rt, the -cs-rt flag). runCrossServerTest refreshes with
	// refreshTok when the real client would: before the Login when the access token is missing or
	// 30 days old, and once after a Login E011.
	refreshTok                    string
	accessTokTime, refreshTokTime int64

	// httpClient/dialGame are OPTIONAL test seams (both nil in production). httpClient overrides the
	// GSL HTTP client (default gsl.DefaultHTTPClient()); dialGame overrides the game-socket dial,
	// threaded into CrossServerLoginParams.DialGame. A test sets both to in-memory transports (an
	// httptest-recorder RoundTripper for GSL, a net.Pipe dial for the game socket) so this whole
	// function's login round-trip runs deterministically under virtual time inside a testing/synctest
	// bubble -- the real HTTP + TCP transports block in the netpoller, which synctest cannot virtualize.
	httpClient *http.Client
	dialGame   func(addr string, timeout time.Duration) (*session.GameConn, error)

	// ipExplicit/portExplicit/zoneExplicit/gameUidExplicit/atExplicit record whether the
	// corresponding -cs-ip/-cs-port/-cs-zone/-cs-gameuid/-cs-at flag was actually typed on the
	// command line (populated via fs.Visit in main(), the same visitedFlags mechanism
	// ignoredCrossServerFlags already uses), as opposed to ip/port/zone/gameUid/at ending up
	// non-empty purely because a loaded session config's field was merged into it (see the
	// "*csAt = applyOverride(cfg.AccessToken, *csAt)" style merge in main()). runCrossServerTest
	// uses these to distinguish a GSL opt=refresh response overriding the operator's own explicit
	// choice (worth a WARN, and worth naming the flag in the message) from it merely overriding/
	// leaving-in-place a config-loaded default (expected, unremarkable, or worded without
	// misattributing it to a flag the operator never typed).
	ipExplicit, portExplicit, zoneExplicit, gameUidExplicit, atExplicit bool

	// interactiveExplicit records whether -interactive was actually typed on the command line, the
	// same fs.Visit-based mechanism as the five *Explicit fields above -- see
	// warnIfInteractiveExplicitlyEmpty's own doc comment for what this enables: distinguishing an
	// explicitly-passed-but-empty -interactive (worth a WARN) from -interactive simply never being
	// passed at all (the ordinary, silent, non-interactive case).
	interactiveExplicit bool
}

// String/GoString are the round-49 regression fix for the MAJOR finding that crossServerTestOpts
// -- which carries live credential-shaped fields rt (refresh token), at (access token),
// shumeiBoxId (anti-fraud device fingerprint), and deviceID -- had no String()/GoString()
// redaction-by-construction, unlike its near-identical sibling CrossServerLoginParams
// (crossserver.go, carrying the same AccessTok/ShumeiBoxId/DeviceID fields) and every other
// credential-carrying struct in the codebase (SessionConfig, deviceIdentity, gsl.GSLOpt,
// LoginParamsInput, CrossServerLoginParams, CrossServerLoginResult, gsl.LoginToken), all of which
// received this exact fix in rounds 47-48. The local variable constructed in main() is held live
// across runCrossServerTest's entire 300+ line body -- every current call site there logs only
// individual, already-redacted/length-only fields, so this is defense-in-depth against a future
// diagnostic line logging the whole struct (e.g. slog.Error("cross-server test failed", "opts", o)
// or fmt.Errorf("config: %+v", o)), which would otherwise fall through to Go's default
// reflection-based struct formatter and print the raw refresh token, access token, and device
// fingerprint in cleartext.
func (o crossServerTestOpts) String() string   { return "[REDACTED crossServerTestOpts]" }
func (o crossServerTestOpts) GoString() string { return o.String() }

// LogValue makes crossServerTestOpts satisfy slog.LogValuer -- round-53 fix. The doc comment's own
// hypothetical example just above (slog.Error("cross-server test failed", "opts", o)) is exactly
// the shape String()/GoString() alone do NOT protect against: slog.NewJSONHandler (the only
// handler main.go ever installs) never consults fmt.Stringer/fmt.GoStringer, only slog.LogValuer,
// which slog resolves before handler dispatch. See gsl.go's gsl.LoginToken.LogValue for the fuller
// rationale, shared across every credential-bearing type in this codebase.
func (o crossServerTestOpts) LogValue() slog.Value { return slog.StringValue(o.String()) }

// configuredLogin is what a reconnect had before a GSL lookup replaced it, and what was replaced:
// the address before the pre-Login lookup, and the access token (with its time) before the first
// lookup of the run that handed back another one.
type configuredLogin struct {
	ip, zone, accessTok          string
	port                         int
	accessTokTime                int64
	addressChanged, tokenChanged bool
}

func (c configuredLogin) String() string       { return "[REDACTED configuredLogin]" }
func (c configuredLogin) GoString() string     { return c.String() }
func (c configuredLogin) LogValue() slog.Value { return slog.StringValue(c.String()) }

// androidInstallFor is the Android install a Login describes: the identity's. Its install time is ta
// #install_time and its afuid's first launch follows it by seconds (AFb1lSDK.java:84-90;
// cn/thinkingdata/android/j.java:78-79), so the Login's two always describe one install (1.0.370
// audit B31, B95). The session's ShuMei install reports the same PackageInfo.firstInstallTime as
// a125 fit: an AndroidInstall created while the session keeps a ShuMei install for this deviceId
// takes its time (auth.LoadOrCreateDeviceIdentityInstalledAt), and a ShuMei install created later
// takes the AndroidInstall's (mintShumeiBoxID). Two made apart, such as an AndroidInstall a guest or
// email Login created before a session config with an older ShuMei install was used, can't be
// brought together without changing a value a server has already seen, so the Login keeps the
// identity's and the difference is logged.
func androidInstallFor(android auth.AndroidInstall, install shumei.Install, deviceID string) auth.AndroidInstall {
	fit := shumeiInstallTime(install, deviceID)
	if !fit.IsZero() && !android.InstallTime.IsZero() && fit.UnixMilli() != android.InstallTime.UnixMilli() {
		slog.Warn("the session's ShuMei install reports another app install time than this device's Android install; "+
			"the Login sends the Android install's (its afuid follows it), so ta #install_time and the ShuMei fingerprint's a125 differ",
			"shumeiFirstInstallTime", fit.UTC(), "androidInstallTime", android.InstallTime.UTC())
	}
	return android
}

// shumeiInstallTime is the app install time (a125 fit) the session's ShuMei install reports for
// deviceID, or zero when it has none or belongs to another deviceId.
func shumeiInstallTime(install shumei.Install, deviceID string) time.Time {
	if in, ok := install.For(deviceID); ok {
		return in.FirstInstallTime
	}
	return time.Time{}
}

// loginShumeiBoxID is the shumeiBoxId the Login carries for the configured one (-cs-shumei or the
// session config's). The client sends the ShuMei id only while ClientSwitch 25 is on, and ""
// otherwise (ShumeiSdkManager.GetLoginSmsdkId, Assembly-CSharp.decompiled.cs:59937, 60044-60058,
// 1.0.370), so a configured value is replayed only then; without a check-version reply it is
// replayed as before. Either way the session config keeps it.
func loginShumeiBoxID(cv *gsl.CheckVersionResponse, configured string) string {
	if configured == "" {
		return ""
	}
	if !cv.ShumeiSDKOn() {
		slog.Info("not sending the configured shumeiBoxId: check-version has ClientSwitch 25 (ShuMei SDK) off, so the real client's Login carries shumeiBoxId \"\"",
			"configuredLen", len(configured))
		return ""
	}
	slog.Info("replaying the configured shumeiBoxId in the Login", "configuredLen", len(configured), "switch25Known", cv != nil)
	return configured
}

// mintsShumeiBoxID reports whether runCrossServerTest registers with ShuMei: -cs-shumei-gen is set,
// no shumeiBoxId was given, and the Login isn't iOS (the fingerprint is an Android profile). Run
// checks the session config's shumeiInstall only then, so a bad one can't stop a run that never
// uses it.
func (o crossServerTestOpts) mintsShumeiBoxID() bool {
	return o.shumeiGen && o.shumeiBoxId == "" && !o.iosMode
}

// runCrossServerTest exercises DoCrossServerLogin directly, using an
// already-known role's connection details (captured from a prior
// account.login.new/push.account.login.new response) instead of running
// the email flow again. If deviceID is given, it overrides this Go
// client's own persisted device identity -- e.g. to reuse a real device's
// identity/fingerprint extracted from its local PlayerPrefs. If rt is
// given, first refreshes the access token via GSL opt=refresh (using that
// device identity) before attempting the SFS reconnect.
func runCrossServerTest(o crossServerTestOpts) {
	// A new Android install takes the app install time the session's ShuMei install already reports
	// for the Login's deviceId (see androidInstallFor).
	ident, err := auth.LoadOrCreateDeviceIdentityInstalledAt(o.iosMode, func(identityDeviceID string) time.Time {
		return shumeiInstallTime(o.shumeiInstall, cmp.Or(o.deviceID, identityDeviceID))
	})
	if err != nil {
		slog.Error("load device identity failed", "error", err)
		os.Exit(1)
	}
	deviceID, airKey := ident.DeviceID, ident.AirKey()
	androidID := ident.AndroidID
	if o.deviceID != "" {
		deviceID = o.deviceID
		airKey = "lwDid_" + gsl.B64OfString(deviceID)
	}
	slog.Info("using device identity", "deviceIdLen", len(deviceID), "airKeyLen", len(airKey), "iosMode", o.iosMode)

	accessTok := o.at
	ip, port, zone, gameUid := o.ip, o.port, o.zone, o.gameUid

	// Snapshot the values as they stood BEFORE the -cs-rt refresh block below can reassign
	// ip/port/zone/gameUid/accessTok to the GSL opt=refresh response's values. The save-back check
	// further down needs to diff the connection's final result against what's actually on
	// disk/was actually passed in -- not against an already-mutated intermediate value -- see
	// crossServerSaveBackNeeded's doc comment for the bug this specifically fixes.
	origIP, origPort, origZone, origAccessTok, origGameUid := ip, port, zone, accessTok, gameUid

	// The token state this run ends up with. A refresh (-cs-rt, or the session config's refreshToken
	// below) replaces it and saves it to the session config right away, so a rotated refresh token
	// survives a Login that fails afterwards.
	refreshTok, accessTokTime, refreshTokTime := o.refreshTok, o.accessTokTime, o.refreshTokTime
	refreshed := false

	// Check-version, as the real client runs on every launch, with the session's zone as `server`.
	// Its reply feeds the Login resVersion (auth.ResVersionFrom, below) and gives the gate host and
	// RSA pubkey of every GSL call this run can make: the -cs-rt refresh, the session config's own
	// refresh, and the game-server lookup. -cs-rt NEEDS it, so a failure stays fatal there.
	// Otherwise the reconnect goes on with resVersion "0" and without the config refresh and the
	// lookup, so a configured address that has moved can't be recovered this run.
	httpClient := o.httpClient
	if httpClient == nil {
		httpClient = gsl.DefaultHTTPClient()
	}
	var cv *gsl.CheckVersionResponse
	var gslRSAPub *rsa.PublicKey
	var gslGateHost string
	if reply, gateHost, err := auth.CheckVersionFor(httpClient, o.iosMode, o.appVersion, o.versionCode, zone, deviceID); err != nil {
		// A forced update is an answer, not a failure: the client stops before GSL and the Login.
		exitIfForcedUpdate(err, nil)
		if o.rt != "" {
			slog.Error("check-version failed", "error", err)
			os.Exit(1)
		}
		slog.Warn(`check-version failed; continuing with resVersion "0" and no GSL refresh or server lookup`, "error", err)
	} else {
		cv = reply
		if pub, err := crypto.ParseRSAPubKeyFromDER(cv.ResMsg.String()); err != nil {
			if o.rt != "" {
				slog.Error("parse RSA pubkey failed", "error", err)
				os.Exit(1)
			}
			slog.Warn("parse RSA pubkey failed; continuing with no GSL refresh or server lookup", "error", err)
		} else {
			gslRSAPub, gslGateHost = pub, gateHost
		}
	}

	if o.rt != "" {
		// The form describes the device the Login describes: its SIM operator on Android, the
		// captured fromCountry/lang on iOS (GetServerListRequest, Assembly-CSharp.decompiled.cs:
		// 77433-77436, 1.0.370), as every other GSL call here sends them (auth.FormDevice). zone is
		// the session's, as the client sends its cached SERVER_ZONE with every opt (:77411, 77437).
		dev := auth.FormDevice(o.iosMode, deviceID, o.device)
		slog.Info("GSL getserverlist (opt=refresh)", "platform", dev.Platform, "zone", zone)
		lsr, err := gsl.GetServerListFor(httpClient, gslGateHost, gslRSAPub, dev, deviceID, gsl.GSLOpt{Opt: "refresh", Rt: o.rt}, zone, o.gameUid)
		if err != nil {
			// Unlike the ErrAuthRejected-gated os.Exit(2) sites elsewhere in this file (the
			// plain-login failure in main(), and the SFS2X cross-server-login failure further
			// down in this function), a gsl.GetServerList error is never gated on errors.Is(err,
			// ErrAuthRejected) here: gsl.GetServerList's own error returns (gsl.go) never wrap it --
			// only the SFS2X handshake/login/cross-server-login paths (conn.go, login.go,
			// crossserver.go) do, since those are the ones that decode an explicit server-side
			// rejection error code from the game server. A GSL result-code rejection is checked
			// separately just below (lsr.Err); this error is a network/HTTP/decode/decrypt
			// failure, which is just a generic failure (1).
			slog.Error("GSL refresh failed", "error", err)
			os.Exit(1)
		}
		slog.Info("GSL refresh response", "code", lsr.Code, "serverListLen", len(lsr.ServerList))
		// A non-zero GSL code is a failure, as in the real client: 211/212 (the refresh token is
		// no longer accepted) exit 2 with a re-auth message, any other code exits 1. An empty
		// server list with code 0 (E120 to the real client) stays handled by the
		// refreshHasUsableData check below, which keeps a fresh token usable on its own.
		if err := lsr.Err(); err != nil && !errors.Is(err, gsl.ErrEmptyServerList) {
			slog.Error("GSL refresh rejected", "error", err)
			exitIfReauthNeeded(err)
			os.Exit(1)
		}
		if !refreshHasUsableData(lsr) {
			// The code was 0 (checked above), but neither a fresh access token nor a server
			// list means this response is useless: falling through
			// would silently reuse the stale accessTok/ip/port/zone/gameUid already in scope,
			// producing a confusing downstream DoCrossServerLogin failure instead of failing clearly
			// here, at the point where the actual problem is known.
			slog.Error("GSL refresh returned no usable data -- likely rejected server-side, recapture the refresh token", "code", lsr.Code)
			// Exit code 2, not the generic 1: a GSL refresh call that comes back with neither a
			// fresh access token nor a usable server list is semantically a rejected/stale
			// session, not a transient local failure -- exactly the class of failure README.md's
			// "Exit code 2 means the session itself is stale ... Login/auth failures (both the
			// plain-login and cross-server-reconnect paths) exit 2 specifically" cron-wrapper
			// contract promises, unqualified, for this path too. Matches the sibling
			// ErrAuthRejected-gated exit-2 sites elsewhere in this function/file.
			os.Exit(2)
		}
		// lsr.At.Token.String() != "", not just lsr.At != nil -- round-53 fix: gsl.go's
		// gsl.LoginServerListRespon.UnmarshalJSON treats any JSON-object-shaped "at" field
		// (including "{}" or one with no/empty "token") as present via gsl.LooksLikeJSONObject, so
		// lsr.At != nil alone doesn't guarantee a usable token. Without this, an empty-token
		// response used to take this success branch, log the misleadingly-normal-looking "fresh
		// access token acquired tokenLen=0", and silently clobber accessTok with "" -- instead
		// of falling through to the "no access token" warn branches below, which already handle
		// this exact "refresh succeeded but no usable token" case correctly for the genuinely-
		// absent-At shape.
		if lsr.At != nil && lsr.At.Token.String() != "" {
			if o.at != "" && o.atExplicit {
				// Only warn when -cs-at was actually typed on the command line: an operator who
				// explicitly passed -cs-at presumably wanted THAT token used, so silently
				// replacing it is worth flagging. When o.at is non-empty purely because a loaded
				// session config's accessToken field was merged into it (o.atExplicit false),
				// replacing a stale config-stored token with a freshly refreshed one is exactly
				// what -cs-rt is FOR -- not a surprising override of operator intent -- so no
				// warning fires for that case.
				slog.Warn("ignoring -cs-at because -cs-rt is set (the GSL refresh response's access token replaces it)")
			}
			accessTok, accessTokTime = lsr.At.Token.String(), int64(lsr.At.Time.Int("at.time"))
			slog.Info("fresh access token acquired", "tokenLen", len(accessTok))
		} else if o.at != "" {
			// Symmetric to the "ignoring -cs-at" warning just above: the refresh call succeeded
			// (refreshHasUsableData already confirmed it returned SOMETHING actionable, just not
			// an access token specifically -- e.g. a server-list-only response), but with no `at`
			// field to replace it, accessTok stays whatever o.at already was. That's silent
			// today: nothing currently points out that this run is proceeding with a possibly-
			// stale access token and got no refresh at all, which is exactly the kind of thing
			// worth knowing before an ec=28/E011 failure downstream -- unlike the warning just
			// above, this one fires regardless of whether the token came from -cs-at or a
			// session config, since the operational risk (an unrefreshed, possibly-stale token)
			// is identical either way; only the wording changes, so it doesn't misattribute a
			// config-sourced value to a flag the operator never actually typed.
			if o.atExplicit {
				slog.Warn("GSL refresh response carried no access token -- continuing with the original -cs-at unrefreshed", "accessTokLen", len(o.at))
			} else {
				slog.Warn("GSL refresh response carried no access token -- continuing with the session config's access token, unrefreshed", "accessTokLen", len(o.at))
			}
		} else {
			// Symmetric to the o.at != "" branch just above, for the opposite (and worse) case: the
			// refresh call succeeded (refreshHasUsableData already confirmed it returned SOMETHING
			// actionable, just not an access token) and there was no -cs-at/session-config access
			// token in scope to begin with either. That leaves accessTok as the empty string it
			// already was -- unlike the "unrefreshed but present" case above, this isn't a stale
			// token, it's LITERALLY no token at all, and the DoCrossServerLogin call below will very
			// likely fail (it validates AccessTok == "" itself). Worth flagging clearly here, at the
			// point where the actual cause is known, rather than only via that downstream failure.
			slog.Warn("GSL refresh response carried no access token, and none was already set -- this run has zero access token and will very likely fail downstream", "code", lsr.Code)
		}
		if len(lsr.ServerList) > 0 {
			// This role's entry first, then lastLoggedServer, then [0] (gsl PickServer).
			srv := *lsr.PickServer(gameUid)
			if overridden := serverListOverrideFlags(ip, o.ipExplicit, port, o.portExplicit, zone, o.zoneExplicit, gameUid, o.gameUidExplicit); len(overridden) > 0 {
				// Symmetric to the "ignoring -cs-at" WARN above, for the same reason (and, as of
				// round 25's fix to serverListOverrideFlags, genuinely the same check: both
				// require the flag to have been explicitly typed AND to carry a real, non-zero
				// value, not just *Explicit alone): an operator-supplied value is about to be
				// silently replaced. Only escalated to WARN when it's actually overriding
				// something the operator explicitly typed with a meaningful value -- a fresh cron
				// run with no prior -cs-ip/-cs-port/-cs-zone/-cs-gameuid overrides at all (e.g.
				// everything came from a session config, nothing was set yet, or a flag was
				// explicitly passed but empty/zero) keeps the plain INFO-level "server selected"
				// log below instead.
				slog.Warn("GSL refresh response's server list is overriding explicitly-passed flag(s)", "overriddenFlags", overridden, "ip", srv.IP, "port", srv.Port, "zone", srv.Zone, "gameUid", srv.GameUid)
			} else {
				slog.Info("server selected", "ip", srv.IP, "port", srv.Port, "zone", srv.Zone, "gameUid", srv.GameUid)
			}
			ip, port, zone, gameUid = srv.IP.String(), srv.Port.Int("port"), srv.Zone.String(), srv.GameUid.String()
		}
		// Keep the refresh token that just worked, or the one the reply rotated it to.
		if lsr.Rt != nil && lsr.Rt.Token.String() != "" {
			refreshTok, refreshTokTime = lsr.Rt.Token.String(), int64(lsr.Rt.Time.Int("rt.time"))
		} else if o.rt != refreshTok {
			refreshTok, refreshTokTime = o.rt, 0
		}
		refreshed = true
		saveRefreshedTokens(o.configSavePath, deviceID, auth.Tokens{AccessTok: accessTok, RefreshTok: refreshTok, AccessTokTime: accessTokTime, RefreshTokTime: refreshTokTime})
	}

	// refreshWithConfigToken trades the session config's refresh token for a fresh access token
	// (GSL opt=refresh) and saves the pair to the session config before any Login uses it. Unlike
	// the older -cs-rt request above, it sends the session's zone and, under iosMode, platform=iOS,
	// as the real client does (auth.RefreshTokens).
	refreshWithConfigToken := func() error {
		if gslRSAPub == nil {
			return errors.New("GSL refresh: check-version failed, so there is no gate host or RSA key")
		}
		t, err := auth.RefreshTokens(auth.TokenRefresh{
			HTTPClient: httpClient, GateHost: gslGateHost, RSAPub: gslRSAPub,
			DeviceID: deviceID, IOSMode: o.iosMode, Zone: zone, GameUid: gameUid, RefreshTok: refreshTok,
			Device: o.device,
		})
		if err != nil {
			return err
		}
		accessTok, accessTokTime = t.AccessTok, t.AccessTokTime
		if t.RefreshTok != "" {
			refreshTok, refreshTokTime = t.RefreshTok, t.RefreshTokTime
		}
		refreshed = true
		saveRefreshedTokens(o.configSavePath, deviceID, auth.Tokens{AccessTok: accessTok, RefreshTok: refreshTok, AccessTokTime: accessTokTime, RefreshTokTime: refreshTokTime})
		if accessTokenStale(gameUid, accessTok, accessTokTime, refreshTok) {
			// Live, a refresh eight days in returned the same at with its original at.time. If GSL
			// does that at 30 days too, every run refreshes before its Login; harmless, but worth
			// seeing in the log.
			slog.Warn("GSL refresh: the access token it returned is still 30 days old, so every run will refresh until GSL issues a new one", "accessTokenTime", accessTokTime)
		}
		return nil
	}

	// Before the Login, refresh when the real client would (gsl.ChooseOpt): no access token, or
	// at.time 30 days old.
	if !refreshed && accessTokenStale(gameUid, accessTok, accessTokTime, refreshTok) {
		slog.Info("access token missing or 30 days old; refreshing it with the session config's refresh token", "accessTokenLen", len(accessTok), "accessTokenTime", accessTokTime)
		if err := refreshWithConfigToken(); err != nil {
			if accessTok == "" {
				slog.Error("GSL refresh failed, and there is no access token to fall back on", "error", err)
				exitIfReauthNeeded(err)
				os.Exit(1)
			}
			if errors.Is(err, gsl.ErrReauthNeeded) {
				// GSL won't refresh this device any more. The old token may still work, so use it
				// while it does; the real client would clear both and re-auth.
				slog.Error("the refresh token is no longer accepted (GSL 211/212); trying the old access token, but bind the device again before it stops working", "error", err)
			} else {
				slog.Warn("GSL refresh failed; trying the old access token", "error", err)
			}
		}
	}

	// Without -cs-rt (whose refresh reply already lists the servers), GSL getserverlist looks the
	// game server up, as the real client does on every cold start (ClearServerNetworkInfo, then
	// GetServerList: Assembly-CSharp.decompiled.cs:9332, 7210-7225, 1.0.370): before every Login,
	// and once more if the address it gave can't be reached. The lookup needs check-version's gate
	// host and RSA key, a gameUid (without one GSL would treat this device as new) and an access
	// token (without one the Login fails anyway).
	var lookup func() (auth.GameServer, error)
	if o.rt == "" && gslRSAPub != nil && gameUid != "" && accessTok != "" {
		lookup = func() (auth.GameServer, error) {
			return auth.LookupGameServer(auth.ServerLookup{
				HTTPClient: httpClient, GateHost: gslGateHost, RSAPub: gslRSAPub,
				DeviceID: deviceID, IOSMode: o.iosMode, Zone: zone, GameUid: gameUid, AccessTok: accessTok,
				Device: o.device,
			})
		}
	}
	// adoptLookup takes a lookup's address and, as the client's SaveGameLoginToken does
	// (Assembly-CSharp.decompiled.cs:12777, 7482-7492), any non-empty token it carried. An access
	// token typed as -cs-at is the operator's choice and stays. A reply that rotates the refresh
	// token is saved to the session config right away, before the Login, as the client stores it
	// before it connects and as a refresh's tokens are saved above: the old refresh token may be
	// dead already, and a Login that fails afterwards must not lose the new one. Its access token
	// goes with it (saveLookupTokens), never a typed -cs-at. A reply with only an access token
	// reaches the session config through the save-back after a successful Login. The token it
	// replaces first in the run, the session's own or the one this run's refresh issued, is kept in
	// configured: the fallback for a Login that refuses the handed-back one, after any lookup.
	lookupAtSaved := false
	// configured is what the session had before a lookup replaced any of it: the fallback for a
	// Login the looked-up address can't take or the looked-up token can't pass. Its address is the
	// pre-Login lookup's alone; at the other sites there is no configured address, or it has just
	// failed.
	var configured configuredLogin
	adoptLookup := func(srv auth.GameServer) {
		ip, port, zone = srv.IP, srv.Port, srv.Zone
		switch {
		case srv.AccessTok == "" || srv.AccessTok == accessTok:
		case o.atExplicit:
			slog.Warn("the GSL lookup reply carries another access token; keeping the -cs-at given on the command line")
		default:
			if !configured.tokenChanged {
				configured.accessTok, configured.accessTokTime, configured.tokenChanged = accessTok, accessTokTime, true
			}
			accessTok, accessTokTime = srv.AccessTok, srv.AccessTokTime
		}
		if srv.RefreshTok != "" {
			rotated := srv.RefreshTok != refreshTok
			refreshTok, refreshTokTime = srv.RefreshTok, srv.RefreshTokTime
			if rotated {
				saveLookupTokens(o.configSavePath, deviceID, srv)
				lookupAtSaved = lookupAtSaved || srv.AccessTok != ""
			}
		}
	}
	lookedUp := false
	addressGiven := gsl.FirstHost(ip) != "" && port > 0
	switch {
	case lookup == nil || o.ipExplicit || o.portExplicit:
		// An address typed on the command line is used as given.
	case !addressGiven:
		slog.Info("no game server address given; looking it up with GSL getserverlist")
		srv, err := lookup()
		if err != nil {
			slog.Error("cross-server login: no game server address given, and the GSL lookup failed", "error", err)
			exitIfReauthNeeded(err)
			os.Exit(1)
		}
		adoptLookup(srv)
		lookedUp = true
	case refreshed:
		// This run's GSL call was the refresh, and the client makes one per cold start. The
		// session config's refresh (auth.RefreshTokens) keeps only the tokens, so the Login goes
		// to the configured address; a refresh that can't reach it is followed by the lookup below.
		// (-cs-rt never gets here: lookup is nil, and its reply's server list is the address.)
	default:
		// A configured address is the fallback. The lookup failing in any way, a 211/212 included,
		// keeps it and changes nothing else (1.0.370 audit B40; what a 211/212 should stop is the
		// user's call, MASTER §6.1 #6).
		slog.Info("looking the game server up with GSL getserverlist before the Login, as the real client does on every cold start; the configured address is the fallback")
		if srv, err := lookup(); err != nil {
			slog.Warn("GSL server lookup failed; logging in at the configured address", "error", err)
		} else if !srv.RoleNamed && !sameGameServer(srv, ip, port, zone) {
			// The entry is GSL's lastLoggedServer or first entry, not one naming this role (live
			// replies name it). The client would log in there without this gameUid or ask for a
			// role (Assembly-CSharp.decompiled.cs:12791-12813); this client logs in with the
			// configured gameUid, so it keeps the configured server, which that role has used.
			slog.Warn("GSL lists a game server without this role's gameUid; logging in at the configured address", "ip", srv.IP, "port", srv.Port, "zone", srv.Zone,
				"configuredIP", ip, "configuredPort", port, "configuredZone", zone)
		} else {
			if !sameGameServer(srv, ip, port, zone) {
				slog.Info("GSL lists a different game server than the configured one; logging in there", "ip", srv.IP, "port", srv.Port, "zone", srv.Zone,
					"configuredIP", ip, "configuredPort", port, "configuredZone", zone)
				configured.ip, configured.port, configured.zone, configured.addressChanged = ip, port, zone, true
			}
			adoptLookup(srv)
			lookedUp = true
		}
	}

	// Symmetric to the port <= 0 check just below, but arguably more important to catch here
	// rather than downstream: crossserver.go's addr := fmt.Sprintf("%s:%d", gsl.FirstHost(p.IP),
	// p.Port) collapses an empty ip to just ":<port>", and Go's "host:port" dial syntax treats an
	// empty host as the LOOPBACK interface -- so this doesn't fail cleanly at all, it silently
	// attempts a real TCP connection to 127.0.0.1/::1 and returns a misleading "connection
	// refused" instead of any indication that no host was ever given. Reachable in practice: a
	// bare -cs-rt with no -cs-ip (and no session config supplying one) leaves ip empty here, and
	// if the GSL opt=refresh response's server list comes back empty, refreshHasUsableData's own
	// check above only guards against BOTH a missing access token AND a missing server list --
	// an empty server list alone, alongside a fresh access token, still passes that check and
	// falls through with ip left exactly as empty as it started. Checked here, after the -cs-rt
	// refresh block above (which can replace ip with a fresh server list entry), so a config/flag
	// omission that IS resolved by -cs-rt doesn't false-positive.
	if gsl.FirstHost(ip) == "" {
		if o.ipExplicit {
			// Distinct from the "never given at all" wording just below: -cs-ip WAS actually typed
			// on the command line (per o.ipExplicit, the same visitedFlags mechanism this file
			// already uses elsewhere -- e.g. the neighboring "ignoring -cs-at" / serverListOverrideFlags
			// call sites, and the identical pattern the -cs-port check just below already applies), it
			// just carried an empty value -- e.g. -cs-ip "" or -cs-ip with no argument consumed.
			// Before this fix, this case logged the exact same "no ip given" message as an ip that
			// was never passed at all, actively misdirecting an operator debugging a simple empty-value
			// typo toward the wrong root cause (did I forget the flag? vs. did I pass it with no value?).
			slog.Error("cross-server login: -cs-ip was given but empty (pass a non-empty ip)")
		} else {
			slog.Error("cross-server login: no ip given (pass -cs-ip or a session config with ip, or omit both ip and port to have GSL look the server up; that needs a working check-version, a gameUid and an access token, and isn't done with -cs-rt)")
		}
		os.Exit(1)
	}

	// DoCrossServerLogin validates AccessTok itself (see its own p.AccessTok == "" check) but has
	// no equivalent check for Port -- an unset/zero port isn't caught there, it's only caught much
	// later by the OS dial call, producing a cryptic "dial tcp 127.0.0.1:0: connect: can't assign
	// requested address" instead of a message that says what's actually missing. Checked here,
	// after the -cs-rt refresh block above (which can replace port with a fresh server list
	// entry), so a config/flag omission that IS resolved by -cs-rt doesn't false-positive.
	if port <= 0 {
		if o.portExplicit {
			// Distinct from the "never given at all" wording just below: -cs-port WAS actually
			// typed on the command line (per o.portExplicit, the same visitedFlags mechanism this
			// file already uses elsewhere -- e.g. the neighboring "ignoring -cs-at" /
			// serverListOverrideFlags call sites -- to tell an explicit flag apart from a value
			// that merely ended up in scope some other way), it just carried an invalid (<=0)
			// value -- a typo'd negative number, most likely. Before this fix, this case logged the
			// exact same "no port given" message as a port that was never passed at all, actively
			// misdirecting an operator debugging a simple typo toward the wrong root cause (did I
			// forget the flag? vs. did I fat-finger the value?).
			slog.Error("cross-server login: invalid -cs-port value (must be positive)", "port", port)
		} else {
			slog.Error("cross-server login: no port given (pass -cs-port or a session config with port, or omit both ip and port to have GSL look the server up; that needs a working check-version, a gameUid and an access token, and isn't done with -cs-rt)")
		}
		os.Exit(1)
	}

	// Symmetric to the ip/port checks just above, and to DoCrossServerLogin's own p.AccessTok == ""
	// check (crossserver.go): that AccessTok check already carries a live-tested citation that an
	// empty value there reliably fails with ec=28/E011, and the identical mechanism applies here.
	// Unlike base-zone login (login.go), which sends an empty "un" field as the normal, expected
	// case, cross-server login (crossserver.go) sends the gameUid value directly as the "un" field
	// on the wire -- so an empty gameUid here isn't just a missing-value formality, it changes actual
	// on-wire behavior. DoCrossServerLogin has no check for it, so today an empty gameUid burns a
	// full dial+login network round-trip only to fail downstream, wrapped in the same ErrAuthRejected
	// path as a real expired/stale session -- actively misdirecting an operator debugging a simple
	// missing-gameUid configuration gap toward the wrong root cause (README.md documents this exact
	// ec=28/E011 signature as meaning an expired/stale session). Checked here, after the -cs-rt
	// refresh block above (which can replace gameUid with a fresh server list entry), so a config/
	// flag omission that IS resolved by -cs-rt doesn't false-positive.
	if gameUid == "" {
		if o.gameUidExplicit {
			// Distinct from the "never given at all" wording just below: -cs-gameuid WAS actually
			// typed on the command line (per o.gameUidExplicit, the same visitedFlags mechanism this
			// file already uses elsewhere -- e.g. the neighboring "ignoring -cs-at" /
			// serverListOverrideFlags call sites, and the identical pattern the -cs-ip/-cs-port checks
			// above already apply), it just carried an empty value -- e.g. -cs-gameuid "". Before this
			// fix, this case logged the exact same "no gameUid given" message as a gameUid that was
			// never passed at all, actively misdirecting an operator debugging a simple empty-value
			// typo toward the wrong root cause (did I forget the flag? vs. did I pass it empty?).
			slog.Error("cross-server login: -cs-gameuid was given but empty (pass a non-empty gameUid) -- an empty gameUid is sent directly as the un field on the wire and reliably fails with ec=28/E011, misleadingly resembling an expired/stale session rather than a missing-gameUid configuration gap")
		} else {
			slog.Error("cross-server login: no gameUid given (pass -cs-gameuid or a session config with gameUid) -- an empty gameUid is sent directly as the un field on the wire and reliably fails with ec=28/E011, misleadingly resembling an expired/stale session rather than a missing-gameUid configuration gap")
		}
		os.Exit(1)
	}

	resVersion := auth.ResVersionFrom(cv, o.iosMode, o.appVersion, o.versionCode)

	shumeiBoxId, shumeiInstall := loginShumeiBoxID(cv, o.shumeiBoxId), o.shumeiInstall
	if !o.shumeiGen && (o.shumeiDevice.WiFi != nil || !o.shumeiDevice.BootTime.IsZero()) {
		slog.Warn("ignoring -cs-shumei-ssid/-cs-shumei-bssid/-cs-shumei-boot without -cs-shumei-gen: they only shape a generated shumeiBoxId")
	}
	if o.shumeiGen && o.shumeiBoxId == "" && o.iosMode {
		// shumei.BoxID registers an Android device profile (os "android", package
		// com.fun.lastwar.gp), while an iOS-mode Login claims com.lastwar.ios -- a pairing the real
		// client can never produce. Stay on the empty shumeiBoxId the server already accepts.
		slog.Warn("ignoring -cs-shumei-gen in iOS mode: it mints an Android device fingerprint, which an iOS Login never carries; continuing with an empty shumeiBoxId (the server accepts it)")
	} else if o.mintsShumeiBoxID() && !cv.ShumeiSDKOn() {
		// With switch 25 off the client never asks the ShuMei SDK and its Login carries
		// shumeiBoxId "" (Assembly-CSharp.decompiled.cs:59937, 60044-60058).
		slog.Info("not generating a shumeiBoxId: check-version has ClientSwitch 25 (ShuMei SDK) off, so the real client sends shumeiBoxId \"\"")
	} else if o.mintsShumeiBoxID() {
		// Register this device with ShuMei's deviceprofile/v4 endpoint to obtain a real
		// device-fingerprint token (the backend-assigned `smid`), instead of sending an empty
		// shumeiBoxId. Optional: the server accepts an empty one (see docs/live-validation.mdx),
		// so this only runs when -cs-shumei-gen is set and no token was already supplied.
		// The fingerprint's app version (a38) names the build this Login claims: the session
		// config's appVersion, or the default Android build's (auth's loginBuild).
		dev := o.shumeiDevice
		dev.AppVersion = cmp.Or(o.appVersion, gsl.AppVersion)
		dev.AndroidID = androidID
		shumeiBoxId, shumeiInstall = mintShumeiBoxID(httpClient, deviceID, dev, o.shumeiInstall, ident.Android.InstallTime, o.configSavePath)
	}
	params := auth.CrossServerLoginParams{
		IP: ip, Port: port, Zone: zone, GameUid: gameUid,
		DeviceID: deviceID, AirKey: airKey,
		AccessTok: accessTok, ShumeiBoxId: shumeiBoxId, ShumeiID: o.shumeiID,
		AndroidID: androidID,
		Handshake: o.handshake, IOSMode: o.iosMode,
		AppVersion: o.appVersion, VersionCode: o.versionCode,
		ResVersion: resVersion,
		NoZstd:     !cv.NewPacketZstd(),
		Device:     o.device,
		// The Android install (afuid, distinct_id, ta #install_time) is this client's one install per
		// state directory, sent for every Android deviceId it logs in as, a -cs-deviceid or a
		// captured one included, as the rest of the Android device is this client's
		// (shumei.HardwareFor). It is not the real phone's for a captured session: no Android capture
		// records those values (1.0.370 audit B31; review M4). Ignored under iosMode.
		Android:  androidInstallFor(ident.Android, shumeiInstall, deviceID),
		DialGame: o.dialGame,
	}
	switch {
	case !o.iosMode:
	case o.device.PhoneModel == "":
		slog.Warn("the session config has no captured device (phone_model, osVersion, mt, idfv, ...), so the iOS Login sends this client's placeholders, " +
			"phone_model \"GoClient\" among them; recapture the real app with cmd/pcap -session-out to replay its own")
	case o.device.Ta == "":
		// A device recorded before -session-out kept the ta: the Login describes the real phone at
		// top level and this client's placeholder device ("unknown", "0.0") inside ta.
		slog.Warn("the session config's captured device has no ta, so the iOS Login sends this client's placeholder ta (#device_model \"unknown\") beside the captured device; " +
			"recapture the real app with cmd/pcap -session-out to replay its own")
	}
	result, err := auth.DoCrossServerLogin(params)
	// tokenRefused: a Login of this run got E011, so the refresh below is due even when the Login
	// after it failed for another reason.
	tokenRefused := errors.Is(err, session.ErrTokenRejected)
	// The configured address and token stay the fallback (1.0.370 audit B40), and only the part that
	// failed is put back, before any other recovery. A listed address that can't be reached is
	// replaced by the configured one, keeping the token the lookup handed back, which no server has
	// refused yet. A server that refuses that token (E011) answered, so its address stays and the
	// token the lookup replaced is tried there: the client's E011 clears only the at and keeps the
	// server it saved and connected to (Assembly-CSharp.decompiled.cs:13637-13641, 12812, 1.0.370).
	// The address goes first, as a configured address that answers can still refuse the lookup's
	// token. The token step follows any lookup that handed one back: the pre-Login one, the one with
	// no address configured, and the one after the address stopped answering. A refresh token the
	// lookup rotated stays: it is the newest one, and already on disk. An access token the lookup
	// handed back and adoptLookup saved is replaced on disk by the one it replaced again, so the next
	// run doesn't start from a token this one has just seen refused.
	retryReplacedToken := func() {
		if err == nil || !configured.tokenChanged || !errors.Is(err, session.ErrTokenRejected) {
			return
		}
		replaced := "the configured token"
		if refreshed {
			replaced = "the token this run's refresh issued"
		}
		slog.Warn("cross-server login: the game server refused the access token the GSL lookup handed back (E011); trying "+replaced+" at the same address", "error", err)
		tokenRefused = true
		accessTok, accessTokTime = configured.accessTok, configured.accessTokTime
		configured.tokenChanged = false
		if lookupAtSaved {
			restoreAccessToken(o.configSavePath, deviceID, accessTok, accessTokTime)
		}
		params.AccessTok = accessTok
		result, err = auth.DoCrossServerLogin(params)
	}
	if err != nil && configured.addressChanged && connectFailed(err) {
		slog.Warn("cross-server login: the game server the GSL lookup listed did not answer; trying the configured address", "error", err)
		ip, port, zone = configured.ip, configured.port, configured.zone
		params.IP, params.Port, params.Zone = ip, port, zone
		result, err = auth.DoCrossServerLogin(params)
		tokenRefused = tokenRefused || errors.Is(err, session.ErrTokenRejected)
	}
	retryReplacedToken()
	if err != nil && lookup != nil && !lookedUp && connectFailed(err) {
		slog.Warn("cross-server login: the game server did not answer; looking it up with GSL getserverlist", "error", err)
		if srv, lookupErr := lookup(); lookupErr != nil {
			slog.Warn("GSL server lookup failed; reporting the original login error", "error", lookupErr)
		} else if sameGameServer(srv, ip, port, zone) {
			slog.Warn("GSL lists the game server that just failed; not retrying")
		} else if !srv.RoleNamed {
			// As before the Login: an entry without this role's gameUid is not the role's server.
			slog.Warn("GSL lists a game server without this role's gameUid; not retrying there", "ip", srv.IP, "port", srv.Port, "zone", srv.Zone)
		} else {
			adoptLookup(srv)
			params.IP, params.Port, params.Zone, params.AccessTok = ip, port, zone, accessTok
			result, err = auth.DoCrossServerLogin(params)
			retryReplacedToken()
		}
	}
	// On E011 the real client clears only at, refreshes it with rt, and logs in again
	// (csharp-native §2.3; Assembly-CSharp.decompiled.cs:13637-13641). Once per run: a token
	// rejected right after a refresh won't improve. An E011 whose retry with the configured token
	// then couldn't reach the server still stands; any other answer to that retry (a ban, a kick, a
	// forced update) ends the run below as it would have.
	if err != nil && (errors.Is(err, session.ErrTokenRejected) || (tokenRefused && connectFailed(err))) && refreshTok != "" && !refreshed {
		slog.Warn("cross-server login: access token rejected (E011); refreshing it with the session config's refresh token and logging in again", "error", err)
		if refreshErr := refreshWithConfigToken(); refreshErr != nil {
			// 211/212 means the device's credentials are gone (exit 2). Anything else (network,
			// another GSL code, no check-version) says nothing about the session, and the next
			// run tries again, so it isn't the exit-2 "session is stale" contract.
			slog.Error("GSL refresh after E011 failed; the next run will try again", "error", refreshErr)
			exitIfReauthNeeded(refreshErr)
			os.Exit(1)
		}
		params.AccessTok = accessTok
		result, err = auth.DoCrossServerLogin(params)
	}
	if err != nil {
		slog.Error("cross-server login failed", "error", err)
		exitIfSessionEnded(err, nil)
		exitIfForcedUpdate(err, nil)
		exitIfAccountBlocked(err)
		if errors.Is(err, session.ErrTokenRejected) {
			if !refreshed {
				slog.Error("the session config's access token has been rotated server-side; every run will fail until it is replaced. " +
					"Recapture: run `tcpdump -i en0 -w login.pcap 'tcp and not port 443'`, cold-start the real app until its main screen loads, " +
					"then `pcap -in login.pcap -session-out ~/.lastwar_goclient_session.json` (see README, \"Recognizing an expired token\")")
			} else {
				slog.Error("the access token was rejected even after a GSL refresh; bind the device again: run the -email flow, then -own-device-session (see docs, \"A device of its own\")")
			}
		}
		// Exit code 2 marks a confirmed server-side auth rejection specifically -- see the
		// matching comment in main() above. A bare TCP dial failure never reaches that point,
		// so it falls through to the generic exit code 1.
		if errors.Is(err, session.ErrAuthRejected) {
			os.Exit(2)
		}
		os.Exit(1)
	}
	conn := result.Conn
	defer func() { _ = conn.Close() }()

	// A serverInfo redirect (e.g. a real server merge moving this account to a different
	// zone/host/port) leaves result.Addr/Zone different from what was actually passed in --
	// and, independently, a -cs-rt refresh (whether or not any redirect also happened) can leave
	// result.AccessTok and/or result.GameUid different from what was actually passed in/on disk.
	// Persist the resolved values back to the session config, if we loaded one, comparing against
	// the ORIGINAL pre-refresh snapshot (origIP/origPort/origZone/origAccessTok/origGameUid, not
	// the possibly-already-refreshed ip/port/zone/gameUid locals -- see crossServerSaveBackNeeded's
	// doc comment) so the next run connects directly, and with a still-valid token/gameUid, instead
	// of re-following the same redirect or reusing values this run already knows were superseded.
	if o.configSavePath != "" {
		if newHost, newPortStr, splitErr := net.SplitHostPort(result.Addr); splitErr == nil {
			if newPort, atoiErr := strconv.Atoi(newPortStr); atoiErr == nil {
				// A refresh token a GSL lookup handed back (adoptLookup) is saved too.
				if crossServerSaveBackNeeded(newHost, newPort, result.Zone, result.AccessTok, result.GameUid, origIP, origPort, origZone, origAccessTok, origGameUid) ||
					refreshTok != o.refreshTok {
					savedIP := newHost
					if newPort == port && slices.Contains(strings.Split(ip, "|"), newHost) {
						savedIP = ip // keep the gateway fallback list the connection came from
					}
					// Another deviceId's install doesn't belong next to this one (see mintShumeiBoxID),
					// and a run that never had one doesn't write an empty stub bound to its deviceId.
					var savedInstall shumei.Install
					if shumeiInstall != (shumei.Install{}) {
						savedInstall, _ = shumeiInstall.For(deviceID)
					}
					// An access token typed as -cs-at is this run's, not the session's: the config
					// keeps its own and its time, or the one a GSL lookup saved there
					// (saveLookupTokens). A refresh's token is the session's and is saved. A config
					// made for another device (the owner rule of saveSessionTokens) holds that
					// device's token, which doesn't go next to this run's deviceId, so the typed
					// one is written as before.
					savedAt, savedAtTime := result.AccessTok, accessTokTime
					if o.atExplicit && result.AccessTok == o.at {
						if onDisk, err := LoadSessionConfig(o.configSavePath); err == nil {
							owner := cmp.Or(onDisk.DeviceID, onDisk.ShumeiInstall.DeviceID)
							if owner == "" || owner == deviceID {
								savedAt, savedAtTime = onDisk.AccessToken, onDisk.AccessTokenTime
							}
						}
					}
					updated := &SessionConfig{
						IP: savedIP, Port: newPort, Zone: result.Zone,
						GameUid: result.GameUid, DeviceID: deviceID,
						// The configured shumeiBoxId, not a minted one: that lives in
						// ShumeiInstall, and storing it here would stop later runs registering.
						ShumeiBoxId: o.shumeiBoxId, AccessToken: savedAt,
						AccessTokenTime: savedAtTime, RefreshToken: refreshTok, RefreshTokenTime: refreshTokTime,
						IOSMode: o.iosMode, AppVersion: o.appVersion, VersionCode: o.versionCode,
						Device: o.device, ShumeiID: o.shumeiID,
						Features: o.features, DuelPolicy: o.duelPolicy, ShumeiInstall: savedInstall,
					}
					if err := SaveSessionConfig(updated, o.configSavePath); err != nil {
						slog.Warn("failed to persist redirected server address to session config", "path", o.configSavePath, "error", err)
					} else {
						slog.Info("persisted redirected server address to session config", "path", o.configSavePath, "newIP", newHost, "newPort", newPort, "newZone", result.Zone)
					}
				}
			}
		}
	}

	// The shumeiId a push.shumei.id carries (about 0.5 s after the Login) is saved as it arrives, for
	// the next iOS Login's ta, as the client saves it in the push handler
	// (PushShumeiIdMessage.lua:14-18: Setting:SetString, then Setting:Save()). So every way this run
	// ends after it keeps it, an exit 1, 2 or 3 included. Set after the save-back above, which
	// writes the configured shumeiId; one pushed during the Login is saved at once.
	conn.OnShumeiID(func(id string) { saveShumeiID(o.configSavePath, deviceID, id) })

	slog.Info("fetching building list (push.init.build)")
	initPush, err := game.FetchInit(conn, 15*time.Second)
	buildings := initPush.Buildings
	if err != nil {
		slog.Error("fetch buildings failed", "error", err)
		exitIfSessionEnded(err, conn)
		// See shouldAbortBeforeInteractive's own doc comment: the exact same bug class round 25
		// closed for CollectAll's two call sites -- a FetchBuildings failure here that isn't
		// evidence of a genuinely dead connection (e.g. a decode/parse failure on one bad frame,
		// not wrapped in a net.Error) must not silently discard an explicit -interactive request
		// (round 26).
		if shouldAbortBeforeInteractive(err, o.interactive != "") {
			// See main()'s identical round-40 fix doc comment: os.Exit skips this function's own
			// `defer conn.Close()` above, so close explicitly before exiting instead of relying
			// on the now-unreachable defer.
			_ = conn.Close()
			os.Exit(1)
		}
	}
	slog.Info("got buildings", "count", len(buildings))
	if initPush.Raw != nil {
		sendCheckDeviceChange(conn)
	}
	if o.runFeature != "" {
		if err := game.RunFeatures(conn, initPush, game.FeatureConfig{DuelPolicy: o.duelPolicy, Force: o.runAnyway}, o.runFeature); err != nil {
			slog.Error("feature run failed", "feature", o.runFeature, "error", err)
			exitIfSessionEnded(err, conn)
			_ = conn.Close()
			os.Exit(1)
		}
		slog.Info("client exiting")
		return
	}
	if o.listBuildings || !o.collect {
		game.PrintBuildings(buildings)
	}
	if o.collect {
		slog.Info("collecting resources")
		if err := game.Collect(conn, initPush, game.FeatureConfig{Enabled: o.features, DuelPolicy: o.duelPolicy}); err != nil {
			slog.Error("collect run had failures", "error", err)
			exitIfSessionEnded(err, conn)
			if shouldAbortBeforeInteractive(err, o.interactive != "") {
				// See the identical round-40 fix's doc comment on the sibling os.Exit(1) above.
				_ = conn.Close()
				os.Exit(1)
			}
		}
	}

	warnIfInteractiveExplicitlyEmpty(o.interactiveExplicit, o.interactive)
	if o.interactive != "" {
		RunInteractive(conn, o.interactive)
	}
	slog.Info("client exiting")
}
