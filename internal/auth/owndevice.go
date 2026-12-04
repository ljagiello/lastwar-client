package auth

import (
	"errors"
	"fmt"
	"lastwar-client/internal/crypto"
	"lastwar-client/internal/gsl"
	"log/slog"
	"net/http"
)

// OwnDeviceSession is what GSL hands this client's own device once it is bound to an account: an
// access/refresh token pair plus the game server of the account's role. Unlike a session config
// captured from the real app, these tokens belong to this device alone, so refreshing them (GSL
// opt=refresh) couldn't invalidate the real app's tokens or the other way round.
//
// EXPERIMENTAL. Confirmed live 2026-10-04: GSL opt=login returned an at/rt pair (at.time is the
// issue time, in unix seconds) and the role's server (its zone and three gateway hostnames). The
// base-zone Login with that token and this client's Android identity got ec=28/E005 while Android
// ta was "{}"; confirmed live 2026-10-13, the same token logs in once Android ta is filled
// (BuildLoginParams, discussion #22).
type OwnDeviceSession struct {
	DeviceID              string
	GameUid               string
	AccessTok, RefreshTok string
	// AccessTokTime/RefreshTokTime are GSL's at.time/rt.time. The 1.0.364 client treats at.time
	// as an issue time and refreshes once it is 30 days old (A-CS:77155-77170).
	AccessTokTime, RefreshTokTime int64
	IP                            string // "|"-delimited gateway hostnames, as GSL lists them
	Port                          int
	Zone                          string
	// IOSMode is the identity the loginKey was traded under. AppVersion/VersionCode are that
	// build, which the issued access token is bound to.
	IOSMode                 bool
	AppVersion, VersionCode string
}

func (s OwnDeviceSession) String() string   { return "[REDACTED OwnDeviceSession]" }
func (s OwnDeviceSession) GoString() string { return s.String() }

// BootstrapOwnDevice exchanges the loginKey that the -email verification flow persisted for this
// device's first token pair (GSL opt=login, exactly what the real client does after an account
// switch), and picks the server of the account's role from the reply. The loginKey is left on disk:
// the real client discards it after this call, but keeping it costs nothing if the server accepts
// it again, and saves a second email code if it does.
func BootstrapOwnDevice(httpClient *http.Client, iosMode bool) (*OwnDeviceSession, error) {
	ident, err := LoadOrCreateDeviceIdentity(iosMode)
	if err != nil {
		return nil, err
	}
	if ident.LoginKey == "" || ident.GameUid == "" {
		return nil, errors.New("own-device bootstrap: no persisted loginKey/gameUid -- run the -email verification flow first, with the same LASTWAR_STATE_DIR")
	}
	// Same build the email bind used, including check-version. The token this call issues is
	// bound to that platform, and the session config records the identity so the next reconnect
	// matches.
	build := loginBuild(iosMode, "", "")
	cv, gateHost, err := gsl.CheckVersionAs(httpClient, build, "", ident.DeviceID)
	if err != nil {
		return nil, err
	}
	pub, err := crypto.ParseRSAPubKeyFromDER(cv.ResMsg.String())
	if err != nil {
		return nil, err
	}
	// zone is the bound role's: the client's role picker caches it as SERVER_ZONE before this
	// opt=login call, which sends it (UIRoleLoginView.lua:110-120; Assembly-CSharp.decompiled.cs:
	// 77411, 77437, 1.0.370). "" for a device bound before the zone was recorded.
	slog.Info("own device: trading loginKey", "platform", build.Platform, "iosMode", iosMode, "zone", ident.Zone)
	lsr, err := gsl.GetServerListFor(httpClient, gateHost, pub, FormDevice(iosMode, ident.DeviceID, CapturedDevice{}), ident.DeviceID,
		gsl.GSLOpt{Opt: "login", LoginKey: ident.LoginKey}, ident.Zone, ident.GameUid)
	if err != nil {
		return nil, err
	}
	s, err := ownDeviceSessionFrom(lsr, ident.DeviceID, ident.GameUid)
	if err != nil {
		return nil, err
	}
	s.IOSMode = iosMode
	s.AppVersion = build.AppVersion
	s.VersionCode = build.VersionCode
	return s, nil
}

// ownDeviceSessionFrom validates a GSL reply (gsl.LoginServerListRespon.Err, a non-empty at) and
// picks the server entry with gsl.LoginServerListRespon.PickServer: this account's gameUid, then
// lastLoggedServer, then the first entry.
func ownDeviceSessionFrom(lsr *gsl.LoginServerListRespon, deviceID, gameUid string) (*OwnDeviceSession, error) {
	if err := lsr.Err(); err != nil {
		if errors.Is(err, gsl.ErrReauthNeeded) {
			return nil, fmt.Errorf("%w (the loginKey is no longer valid: re-run the -email flow)", err)
		}
		return nil, err
	}
	if lsr.At == nil || lsr.At.Token.String() == "" {
		return nil, errors.New("GSL reply carried no access token")
	}
	srv := *lsr.PickServer(gameUid)
	// PickServer falls back to lastLoggedServer, then the first entry. An entry naming another
	// gameUid is another role of the account, so it is refused rather than written into this role's
	// config (the rule LookupGameServer applies); an entry without a gameUid can't be told apart.
	if g := srv.GameUid.String(); gameUid != "" && g != "" && g != gameUid {
		return nil, fmt.Errorf("GSL listed no server for gameUid %s (its pick, id %s, is gameUid %s); the role may not be reachable through opt=login with this account's loginKey. Bind again from a fresh LASTWAR_STATE_DIR, without -server or with the account's top-level role", gameUid, srv.ID, g)
	}
	slog.Info("own device: GSL server selected", "id", srv.ID, "zone", srv.Zone, "ip", srv.IP, "port", srv.Port,
		"serverListLen", len(lsr.ServerList), "lastLoggedServer", lsr.LastLoggedServer)
	s := &OwnDeviceSession{
		DeviceID:      deviceID,
		GameUid:       gameUid,
		AccessTok:     lsr.At.Token.String(),
		AccessTokTime: int64(lsr.At.Time.Int("at.time")),
		IP:            srv.IP.String(),
		Port:          srv.Port.Int("port"),
		Zone:          srv.Zone.String(),
	}
	if g := srv.GameUid.String(); g != "" {
		s.GameUid = g
	}
	if lsr.Rt != nil {
		s.RefreshTok = lsr.Rt.Token.String()
		s.RefreshTokTime = int64(lsr.Rt.Time.Int("rt.time"))
	}
	return s, nil
}
