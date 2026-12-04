package game

import (
	"fmt"
	"log/slog"

	"lastwar-client/internal/session"
	"lastwar-client/internal/sfs"
)

// Season Green progress rewards (1.0.371 audit D8: SL-6, SEASON-LUA-V1), OPT-IN, claims only.
// Static-only, from Lua 845 (1.0.371) and tables 40863, not sent live yet; every Lua citation in
// this file is Lua 845.
//
// A SeasonGreen entry (type 246, EnumType.lua:6357) that passes CheckIsSend goes to
// SeasonGreenManager:InitData (ActivityListDataManager.lua:542-546; SeasonGreenManager.lua:42-45).
// While it is active, that is open (startTime <= now < endTime), the login server's main season
// type is Mummy (4) and the account is in season (SeasonGreenManager.lua:67-69;
// SeasonUtil.lua:1446-1471), Init sends season.green.city.activity.progress.info with no params
// (SeasonGreenManager.lua:21-27; SeasonGreenCityProgressInfoMessage.lua:4-6). A Season 7 config is
// type 4 (MummyV2 is type 4, type1 1), and its hub maps type 246 to the Season Green panel
// (Season_4_1, SeasonActivityManager.lua:351, 383-386, 500-515).
//
// The reply (SeasonGreenManager.lua:377-391) carries greenCityNumber (the progress, 0 when absent),
// rewardRecord (the claimed indexes) and rewardInfo[{index, num, reward}]; the client derives each
// entry's state, 1 when its index is in rewardRecord, else 0 (:386-388): state is not on the wire.
// An entry is claimable when state == 0 and greenCityNumber >= num (GetGreenCityCanGetReward,
// :407-421; GreenRewardItem.lua:83-87), and its box sends
// season.green.city.activity.progress.get.reward {index: Int}
// (SeasonGreenCityProgressGetRewardMessage.lua:4-7). An entry without index or num is skipped.
//
// Never sent: the greening march itself (MarchToGreen, SeasonGreenManager.lua:231-240). No error
// code is registered as benign: every reply is logged at Info and an errorCode stops the claims.
const (
	seasonGreenFeature      = "season-green-rewards"
	seasonGreenActType      = 246 // EnumActivity.SeasonGreen
	seasonGreenInfoCmd      = "season.green.city.activity.progress.info"
	seasonGreenRewardCmd    = "season.green.city.activity.progress.get.reward"
	seasonGreenMummyMapType = 4 // SeasonMapType.Mummy (EnumType.lua:3888-3899)
)

func init() {
	registerFeature(Feature{
		Name:    seasonGreenFeature,
		Summary: "OPT-IN: in a Mummy season (S3, S7), claim the Season Green progress rewards the green city count reached (static-only, not validated live)",
		Run:     runSeasonGreenRewards,
	})
}

func runSeasonGreenRewards(conn *session.GameConn, in *Init) error {
	if in == nil || in.Raw == nil {
		return nil
	}
	s := Activities(conn, in)
	now := evNow().UnixMilli()
	var act *Activity
	for _, a := range s.Open(seasonGreenActType) {
		if seasonActivityOpenAt(a, now) {
			act = &a
			break
		}
	}
	if act == nil {
		return nil
	}
	season := evSeasonID(in)
	if season <= 0 {
		slog.Info(seasonGreenFeature+": a Season Green activity is listed, but the account is not in season; nothing sent", "activity", act.ID)
		return nil
	}
	// The client compares the login server's config type (SeasonUtil.GetSeasonType,
	// SeasonUtil.lua:381-399); evSeasonID already requires both servers to run the same season.
	cfg, cfgID, ok := evSeasonConfig(in)
	if !ok {
		slog.Warn(seasonGreenFeature+": init playerServerSeasonInfo.seasonConfigId is missing or not in table lw_season; skipping",
			"season", season, "seasonConfigId", cfgID, "tableVersion", tableVersion)
		return nil
	}
	if cfg.typ != seasonGreenMummyMapType {
		slog.Info(seasonGreenFeature+": the season is not a Mummy season; the client sends nothing",
			"season", season, "seasonConfigId", cfgID, "type", cfg.typ)
		return nil
	}
	// The progress read carries no activity id: one read covers the event.
	info, err := s.Info(seasonGreenFeature+" progress info", seasonGreenInfoCmd, *act, sfs.NewSFSObject())
	if err != nil {
		return err
	}
	count, _ := evNum(info, "greenCityNumber")
	due, skipped, ok := seasonGreenDue(info, count)
	slog.Info(seasonGreenFeature+": progress info", "activity", act.ID, "season", season, "keys", info.Keys(),
		"greenCityNumber", count, "rewards", len(evObjects(info, "rewardInfo")), "claimed", len(evNums(info, "rewardRecord")),
		"skipped", skipped, "due", due)
	if !ok {
		slog.Warn(seasonGreenFeature+": rewardRecord is present but not a list of numbers; claiming nothing rather than guess what is claimed",
			"activity", act.ID)
		return nil
	}
	b := &evBatch{conn: conn}
	for _, idx := range due {
		p := sfs.NewSFSObject()
		p.PutInt("index", int32(idx))
		if !evTaskSend(b, fmt.Sprintf("%s: reward index %d (activity %d)", seasonGreenFeature, idx, act.ID), seasonGreenRewardCmd, p) {
			break // a command not validated live: an error stops the claims
		}
	}
	if len(due) > 0 {
		s.Forget(seasonGreenInfoCmd, *act)
	}
	return b.err()
}

// seasonGreenDue lists, in reply order, the rewardInfo indexes GetGreenCityCanGetReward counts
// (SeasonGreenManager.lua:386-388, 407-421): not in rewardRecord and count >= num. skipped counts
// the entries without an index or a num. ok is false, and due empty, when rewardRecord is present
// but not an array of numbers (the client walks it with ipairs, :379-384): an unread record would
// make every reached reward look unclaimed.
func seasonGreenDue(info *sfs.SFSObject, count int64) (due []int64, skipped int, ok bool) {
	claimed := map[int64]bool{}
	record := evNums(info, "rewardRecord")
	if v, has := info.Get("rewardRecord"); has && seasonNumArrayLen(v.Val) != len(record) {
		return nil, 0, false
	}
	for _, idx := range record {
		claimed[idx] = true
	}
	for _, r := range evObjects(info, "rewardInfo") {
		idx, okIdx := evNum(r, "index")
		need, okNum := evNum(r, "num")
		if !okIdx || !okNum {
			skipped++
			continue
		}
		if !claimed[idx] && count >= need {
			due = append(due, idx)
		}
	}
	return due, skipped, true
}

// seasonNumArrayLen is the element count of an array value evNums reads, -1 for any other value,
// so a count different from evNums' means an element or the whole value was unreadable.
func seasonNumArrayLen(v any) int {
	switch a := v.(type) {
	case *sfs.SFSArray:
		return len(a.Items())
	case []int16:
		return len(a)
	case []int32:
		return len(a)
	case []int64:
		return len(a)
	case []string:
		return len(a)
	}
	return -1
}
