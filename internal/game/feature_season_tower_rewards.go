package game

import (
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"lastwar-client/internal/session"
	"lastwar-client/internal/sfs"
)

// Season tower stage and group rewards (1.0.371 audit D8: SL-6; 1.0.370 G50), OPT-IN, claims only.
// Static-only, from Lua 845 (1.0.371) and tables 40863, not sent live yet; every Lua citation in
// this file is Lua 845.
//
// Every init makes the client send season.tower.info with no params (InitMessage.lua:587-589;
// LWSeasonTowerManager.lua:77-89; SeasonTowerInfoMessage.lua:4-6); there is no activity entry and
// no season gate. The reply (LWSeasonTowerManager.lua:91-135) is a tower only when it carries
// startTime, endTime, group (a season_tower_group row) and score (:92-96); at endTime the client
// drops it (:144-155). Its scoreRewardList is a ";"-joined string of the 0-based indexes of the
// group's claimed score rewards (:106-110, 473-476), and each stageList entry carries stageId,
// openTime, floor and stageRewardList, a ";"-joined string of the claimed floors
// (LWSeasonTowerStage.lua:24-35; LWSeasonTowerManager.lua:502-506).
//
// No reward state is on the wire: the client computes it (SeasonTowerConfig.RewardState,
// EnumType.lua:18450-18457) from the tables. A group score reward (season_tower_group.score_reward,
// "score;rewardId;titleId" items, LWSeasonTowerGroupTemplate.lua:91-102) is claimable when its
// score <= score and its index is not claimed (GetGroupScoreRewards, LWSeasonTowerManager.lua:
// 463-485); a stage reward (season_tower_stage.stage_reward, "floor;rewardId" items,
// LWSeasonTowerStageTemplate.lua:36-77) when its floor <= the stage's floor and the floor is not
// claimed (GetStageScoreRewards, :487-515). The reward window opens only from the tower scene's
// main view (UISeasonTowerMainView.lua:665-671). The entrance shows while stageList is non-empty or
// the group is a summary group (IsShowEntrance, LWSeasonTowerManager.lua:733-746), but it enters
// the scene (EnterScene, :244-257) only outside a summary group (OnCityEntranceButtonClick and
// OnAlertTowerBubbleClick open the finish-reward view there, :259-273, 953-955) and once a stage is
// open (IsPreview opens the preview while no stage has now > openTime, :244-248, 748-760;
// LWSeasonTowerStage.lua:57-60). The window shows its claim-all button only when the open tab has
// a claimable reward and sends season.tower.reward {stageId: Int}, -1 for the group tab
// (LWUISeasonTowerRewardView.lua:123-130, 191-206; LWSeasonTowerManager.lua:517-519;
// SeasonTowerRewardMessage.lua:4-7): one request claims a whole tab, so this feature sends at most
// one per stage and one for the group. A row's own button sends the same request
// (LWUISeasonTowerRewardCellComponent.lua:81-86, 148-168).
//
// The floors and the score come from season.tower.battle, which this feature never sends; it only
// claims. Never sent either: season.tower.box.award, the summary group's safe box
// (LWSeasonTowerManager.lua:961-966; UISeasonTowerFinishRewardView.lua:196-201). The client offers
// it in a summary group (is_summary_group 1, LWSeasonTowerGroupTemplate.lua:163-165) with a
// non-empty highScoreReward until rewardState is 1 (LWSeasonTowerManager.lua:767-788, 949-955),
// but what highScoreReward holds and what the server checks are untraced, so the box is held until
// its precondition is traced (1.0.371 decision D8). A group or stage id the hand-copied tables
// below lack has no template in the client either, so it claims nothing; a claimed list that is
// not a string skips its tab with a Warn. No error code is registered as benign: every reply is
// logged at Info and an errorCode stops the claims.
const (
	seasonTowerFeature   = "season-tower-rewards"
	seasonTowerInfoCmd   = "season.tower.info"
	seasonTowerRewardCmd = "season.tower.reward"
	seasonTowerGroupTab  = -1 // the stageId of the group tab
	// seasonTowerScoreStep and seasonTowerFloorStep are the thresholds' spacing: in tables 40863
	// every score_reward reads 50, 100, ... and every stage_reward 10, 20, ...
	// (TestSeasonTowerTablesMatchTheDump pins both).
	seasonTowerScoreStep = 50
	seasonTowerFloorStep = 10
)

// seasonTowerGroupScoreRewards is table season_tower_group (tables 40863): id -> the number of
// score_reward items, the i-th (from 1) needing score i * seasonTowerScoreStep. The summary groups
// (6014, 6024, 7014) have none.
var seasonTowerGroupScoreRewards = map[int32]int{
	6011: 160, 6012: 160, 6013: 160, 6014: 0,
	6021: 160, 6022: 160, 6023: 160, 6024: 0,
	7011: 160, 7012: 160, 7013: 160, 7014: 0,
}

// seasonTowerSummaryGroups is table season_tower_group's is_summary_group 1 rows (tables 40863): in
// them the entrance opens only the finish-reward view, never the reward window
// (LWSeasonTowerGroupTemplate.lua:163-165; LWSeasonTowerManager.lua:259-273, 953-955).
var seasonTowerSummaryGroups = map[int32]bool{6014: true, 6024: true, 7014: true}

// seasonTowerStageFloorRewards is table season_tower_stage (tables 40863): id -> the number of
// stage_reward items, the i-th (from 1) at floor i * seasonTowerFloorStep.
var seasonTowerStageFloorRewards = map[int32]int{
	60111: 200, 60112: 200, 60113: 200, 60114: 200,
	60121: 200, 60122: 200, 60123: 200, 60124: 200,
	60131: 200, 60132: 200, 60133: 200, 60134: 200,
	60211: 200, 60212: 200, 60213: 200, 60214: 200,
	60221: 200, 60222: 200, 60223: 200, 60224: 200,
	60231: 200, 60232: 200, 60233: 200, 60234: 200,
	70111: 200, 70112: 200, 70113: 200, 70114: 200,
	70121: 200, 70122: 200, 70123: 200, 70124: 200,
	70131: 200, 70132: 200, 70133: 200, 70134: 200,
}

func init() {
	registerFeature(Feature{
		Name:    seasonTowerFeature,
		Summary: "OPT-IN: claim the season tower's reached group score and stage floor rewards, one claim-all per tab; never the safe box (static-only, not validated live)",
		Run:     runSeasonTowerRewards,
	})
}

func runSeasonTowerRewards(conn *session.GameConn, in *Init) error {
	if in == nil || in.Raw == nil {
		return nil
	}
	msg, err := session.SendAndWait(conn, seasonTowerFeature+": tower info", seasonTowerInfoCmd, sfs.NewSFSObject())
	if err != nil {
		return err
	}
	info := msg.Params
	start, okStart := evNum(info, "startTime")
	end, okEnd := evNum(info, "endTime")
	group, okGroup := evNum(info, "group")
	score, okScore := evNum(info, "score")
	stages := evObjects(info, "stageList")
	slog.Info(seasonTowerFeature+": tower info", "keys", info.Keys(), "group", group, "score", score,
		"startTime", start, "endTime", end, "stages", len(stages))
	if !okStart || !okEnd || !okGroup || !okScore {
		slog.Info(seasonTowerFeature + ": the reply is no running tower (startTime, endTime, group or score missing); nothing to claim")
		return nil
	}
	now := evNow().UnixMilli()
	if now >= end {
		slog.Info(seasonTowerFeature+": the tower has ended; the client hides it", "endTime", end)
		return nil
	}
	if len(stages) == 0 {
		slog.Info(seasonTowerFeature+": the reply lists no stages, so no reward window; nothing to claim", "group", group)
		return nil
	}
	if seasonTowerSummaryGroups[int32(group)] {
		slog.Info(seasonTowerFeature+": a summary group: the client opens only the finish-reward view, not the reward window; nothing to claim", "group", group)
		return nil
	}
	if !seasonTowerAnyStageOpen(stages, now) {
		slog.Info(seasonTowerFeature+": no stage is open yet: the client opens only the preview, not the reward window; nothing to claim", "group", group)
		return nil
	}
	due := seasonTowerDue(info, int32(group), score, stages)
	slog.Info(seasonTowerFeature+": claimable tabs", "group", group, "score", score, "due", due)
	b := &evBatch{conn: conn}
	for _, id := range due {
		p := sfs.NewSFSObject()
		p.PutInt("stageId", id)
		if !evTaskSend(b, fmt.Sprintf("%s: stage %d", seasonTowerFeature, id), seasonTowerRewardCmd, p) {
			break // a command not validated live: an error stops the claims
		}
	}
	return b.err()
}

// seasonTowerAnyStageOpen is the negation of the client's IsPreview over a non-empty stageList:
// some stage has now > openTime, an absent openTime reading as 0 (LWSeasonTowerManager.lua:748-760;
// LWSeasonTowerStage.lua:24-26, 57-60).
func seasonTowerAnyStageOpen(stages []*sfs.SFSObject, now int64) bool {
	for _, st := range stages {
		if open, _ := evNum(st, "openTime"); now > open {
			return true
		}
	}
	return false
}

// seasonTowerDue lists the tabs with a claimable reward: the group (-1) first, then the stages by
// stageId, as the client sorts them (LWSeasonTowerManager.lua:120-122).
func seasonTowerDue(info *sfs.SFSObject, group int32, score int64, stages []*sfs.SFSObject) []int32 {
	var due []int32
	if n, known := seasonTowerGroupScoreRewards[group]; !known {
		slog.Info(seasonTowerFeature+": group not in table season_tower_group; its score rewards are unknown", "group", group, "tableVersion", tableVersion)
	} else if claimed, ok := seasonTowerClaimed(info, "scoreRewardList"); !ok {
		slog.Warn(seasonTowerFeature+": scoreRewardList is not a \";\"-joined list; skipping the group rewards", "group", group)
	} else {
		for i := 0; i < n; i++ {
			if int64(i+1)*seasonTowerScoreStep <= score && !claimed[int64(i)] {
				due = append(due, seasonTowerGroupTab)
				break
			}
		}
	}
	var ids []int32
	for _, st := range stages {
		id, ok := evNum(st, "stageId")
		if !ok {
			continue
		}
		n, known := seasonTowerStageFloorRewards[int32(id)]
		if !known {
			slog.Info(seasonTowerFeature+": stage not in table season_tower_stage; its rewards are unknown", "stageId", id, "tableVersion", tableVersion)
			continue
		}
		claimed, ok := seasonTowerClaimed(st, "stageRewardList")
		if !ok {
			slog.Warn(seasonTowerFeature+": stageRewardList is not a \";\"-joined list; skipping the stage", "stageId", id)
			continue
		}
		floor, _ := evNum(st, "floor")
		for i := 1; i <= n; i++ {
			if f := int64(i) * seasonTowerFloorStep; f <= floor && !claimed[f] {
				ids = append(ids, int32(id))
				break
			}
		}
	}
	slices.Sort(ids)
	return append(due, slices.Compact(ids)...)
}

// seasonTowerClaimed reads a claimed list as the client does: string.split(s, ";") of a string,
// each item tonumber'd (LWSeasonTowerManager.lua:106-110; LWSeasonTowerStage.lua:28-32). Absent or
// empty is nothing claimed. ok is false when it is not a string or an item is not a number, so the
// caller skips that tab rather than guess.
func seasonTowerClaimed(o *sfs.SFSObject, key string) (map[int64]bool, bool) {
	out := map[int64]bool{}
	v, has := o.Get(key)
	if !has {
		return out, true
	}
	s, isString := v.Val.(string)
	if !isString {
		return nil, false
	}
	for _, item := range strings.Split(s, ";") {
		if item = strings.TrimSpace(item); item == "" {
			continue
		}
		n, err := strconv.ParseInt(item, 10, 64)
		if err != nil {
			return nil, false
		}
		out[n] = true
	}
	return out, true
}
