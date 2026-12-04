package auth

import (
	"strings"
	"testing"

	"lastwar-client/internal/gsl"
	"lastwar-client/internal/session"
	"lastwar-client/internal/sfs"
	"lastwar-client/internal/testutil"
)

// iosBuildCases are the two builds an iOS Login claims after the built-in iOS build moved to the
// 1.0.371 app's 1.0.371/922: a run without a build in its session config (a fresh bind,
// -own-device-session, bare flags) claims the new default, and a session config captured from
// 1.0.370/918 keeps claiming its own build, since its token was issued under it.
var iosBuildCases = []struct {
	name              string
	app, code         string // the session config's build; "" = the built-in default
	wantApp, wantCode string
}{
	{"built-in default", "", "", "1.0.371", "922"},
	{"config captured from 1.0.370", "1.0.370", "918", "1.0.370", "918"},
}

// iosBuildLoginServer accepts one Login, reports its p on seen, replies with updateType 3 and
// pushes an empty init.
func iosBuildLoginServer(seen chan<- *sfs.SFSObject) func(*session.GameConn) {
	return func(server *session.GameConn) {
		env, err := server.ReadEnvelope()
		if err != nil {
			return
		}
		var p *sfs.SFSObject
		if pv, ok := env.Content.Get("p"); ok {
			p, _ = pv.Val.(*sfs.SFSObject)
		}
		seen <- p
		if err := server.SendEnvelope(session.ControllerSystem, session.ActionLogin, loginReplyWithUpdate(3, "1.0.371", false)); err != nil {
			return
		}
		_ = server.SendExtension("init", sfs.NewSFSObject())
	}
}

// checkIOSBuildClaimed checks every place an iOS Login's build reaches on this side: the Login's
// appVersion and versionCode (GameEntry.Sdk.Version/VersionCode, Assembly-CSharp.decompiled.cs:
// 83160-83162, 1.0.371), ta's #app_version, lw_version and lw_buildcode, the update-gate Info line,
// and the connection's AppVersion, which noticeClaimable compares a notice's rewardVersion with.
func checkIOSBuildClaimed(t *testing.T, p *sfs.SFSObject, conn *session.GameConn, log, wantApp, wantCode string) {
	t.Helper()
	if p == nil {
		t.Fatal("the Login carried no params")
	}
	if got := p.GetString("appVersion"); got != wantApp {
		t.Errorf("Login appVersion = %q, want %q", got, wantApp)
	}
	if got := p.GetString("versionCode"); got != wantCode {
		t.Errorf("Login versionCode = %q, want %q", got, wantCode)
	}
	ta := p.GetString("ta")
	for _, want := range []string{`"#app_version":"` + wantApp + `"`, `"lw_version":"` + wantApp + `"`, `"lw_buildcode":"` + wantCode + `"`} {
		if !strings.Contains(ta, want) {
			t.Errorf("ta missing %s: %s", want, ta)
		}
	}
	var gate string
	for _, line := range strings.Split(log, "\n") {
		if strings.Contains(line, "login reply: update gate") {
			gate = line
		}
	}
	if !strings.Contains(gate, "level=INFO") || !strings.Contains(gate, " appVersion="+wantApp) {
		t.Errorf("update-gate line %q, want it at Info with appVersion=%s; log %q", gate, wantApp, log)
	}
	if got := conn.AppVersion(); got != wantApp {
		t.Errorf("Conn.AppVersion() = %q, want %q", got, wantApp)
	}
}

// TestLoginClaimsTheIOSBuild: the base-zone iOS Login (a fresh bind or a run without a session
// config) asks check-version as the build it then claims everywhere.
func TestLoginClaimsTheIOSBuild(t *testing.T) {
	for _, c := range iosBuildCases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("LASTWAR_STATE_DIR", "")
			logs := captureAuthLog(t)
			seen := make(chan *sfs.SFSObject, 1)
			addr := session.StartFakeGameServer(t, iosBuildLoginServer(seen))
			host, port := testutil.SplitHostPortInt(t, addr)
			_, queries := loginRecordingGSL(t, liveCheckVersionTables, gsl.LoginServerListRespon{
				Code:       "0",
				ServerList: []gsl.LoginServerInfo{{IP: gsl.FlexString(host), Port: testutil.FlexPort(port), Zone: "APS1", GameUid: "uid-1"}},
				At:         &gsl.LoginToken{Token: "tok-1"},
			})

			result, err := Login(LoginOptions{IOSMode: true, AppVersion: c.app, VersionCode: c.code})
			if err != nil {
				t.Fatalf("Login: %v", err)
			}
			defer func() { _ = result.Conn.Close() }()

			qs := queries()
			if len(qs) != 1 {
				t.Fatalf("check-version calls = %d, want 1", len(qs))
			}
			if q := qs[0]; q.Get("platform") != "iOS" || q.Get("appVersion") != c.wantApp || q.Get("buildId") != c.wantCode {
				t.Errorf("check-version platform/appVersion/buildId = %s/%s/%s, want iOS/%s/%s",
					q.Get("platform"), q.Get("appVersion"), q.Get("buildId"), c.wantApp, c.wantCode)
			}
			checkIOSBuildClaimed(t, <-seen, result.Conn, logs.String(), c.wantApp, c.wantCode)
		})
	}
}

// TestDoCrossServerLoginClaimsTheIOSBuild: the reconnect the cron runs claims the session
// config's build, or the built-in one when the config names none and the caller passes none
// (reconnectBuild gives a config without a build LegacyConfigBuild instead).
func TestDoCrossServerLoginClaimsTheIOSBuild(t *testing.T) {
	for _, c := range iosBuildCases {
		t.Run(c.name, func(t *testing.T) {
			logs := captureAuthLog(t)
			seen := make(chan *sfs.SFSObject, 1)
			addr := session.StartFakeGameServer(t, iosBuildLoginServer(seen))
			host, port := testutil.SplitHostPortInt(t, addr)
			result, err := DoCrossServerLogin(CrossServerLoginParams{
				IP: host, Port: port, Zone: "APS1", GameUid: "uid-1", DeviceID: "dev-1", AirKey: "airkey-1", AccessTok: "tok-1",
				IOSMode: true, AppVersion: c.app, VersionCode: c.code,
			})
			if err != nil {
				t.Fatalf("DoCrossServerLogin: %v", err)
			}
			defer func() { _ = result.Conn.Close() }()
			checkIOSBuildClaimed(t, <-seen, result.Conn, logs.String(), c.wantApp, c.wantCode)
		})
	}
}
