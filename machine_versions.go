package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"subandshare/internal/panel"
)

type panelUpdateInfo struct {
	Channel         string `json:"channel"`
	CurrentVersion  string `json:"currentVersion"`
	LatestVersion   string `json:"latestVersion"`
	UpdateAvailable bool   `json:"updateAvailable"`
}

var (
	releaseTag = regexp.MustCompile(`^v?[0-9]{1,9}\.[0-9]{1,9}\.[0-9]{1,9}$`)
	devTag     = regexp.MustCompile(`^dev\+[0-9a-fA-F]{7,40}$`)
	updateID   = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)
)

func sameVersion(a, b string) bool {
	return strings.TrimPrefix(a, "v") == strings.TrimPrefix(b, "v")
}

func readPanelUpdate(ctx context.Context, p *panel.Client, current string) (panelUpdateInfo, error) {
	var info panelUpdateInfo
	if err := p.Do(ctx, "GET", "/server/getPanelUpdateInfo", nil, &info); err != nil {
		return info, err
	}
	valid := info.Channel == "stable" && releaseTag.MatchString(info.LatestVersion) ||
		info.Channel == "dev" && devTag.MatchString(info.LatestVersion)
	if !valid || info.CurrentVersion == "" {
		return info, errors.New("面板返回的升级通道或版本信息无效")
	}
	// On the stable channel a dev build reports its base release here,
	// while /status identifies the running build by commit.
	if !(info.Channel == "stable" && devTag.MatchString(current)) && !sameVersion(current, info.CurrentVersion) {
		return info, errors.New("面板上报的当前版本不一致，请稍后重新检查")
	}
	return info, nil
}

func readXrayVersions(ctx context.Context, p *panel.Client) ([]string, error) {
	var tags []string
	if err := p.Do(ctx, "GET", "/server/getXrayVersion", nil, &tags); err != nil {
		return nil, err
	}
	// Preserve the panel's release order and exact path segment for installation.
	versions := []string{}
	seen := make(map[string]bool)
	for _, tag := range tags {
		key := strings.TrimPrefix(tag, "v")
		if releaseTag.MatchString(tag) && !seen[key] {
			versions = append(versions, tag)
			seen[key] = true
		}
	}
	return versions, nil
}

func (s *server) manageMachineVersions(ctx context.Context, c config, action string, b []byte) (any, error) {
	var req struct{ ID, Component, Current, Target, Channel, RunID string }
	if json.Unmarshal(b, &req) != nil || (req.RunID != "" && !updateID.MatchString(req.RunID)) {
		return nil, errors.New("版本请求无效")
	}
	p, st, err := s.panelStatus(ctx, c, req.ID)
	if err != nil {
		return nil, err
	}
	result := jsonObj{"version": st.Version, "xrayVersion": st.Xray.Version, "xray": st.Xray.State}
	if action == "machineVersionStatus" {
		if req.RunID != "" {
			// The status file can still describe the previous update during a
			// restart. Keep nanosecond run IDs as strings across the browser.
			var job struct {
				RunID, State string
				ExitCode     int
			}
			if err := p.Do(ctx, "GET", "/server/getUpdateStatus", nil, &job); err != nil {
				return nil, err
			}
			result["updateState"] = "pending"
			if job.RunID == req.RunID && (job.State == "success" || job.State == "failed") {
				result["updateState"], result["exitCode"] = job.State, job.ExitCode
			}
		}
		return result, nil
	}

	// Re-read the chosen component on submit under the normal write lock.
	// No browser-supplied URL, arbitrary tag or implicit channel change.
	apply := action == "machineVersionApply"
	stale := errors.New("当前版本或可用版本已变化，请重新检查后确认")
	switch req.Component {
	case "panel":
		info, err := readPanelUpdate(ctx, p, st.Version)
		if err != nil {
			return nil, err
		}
		if !apply {
			result["panel"] = info
			return result, nil
		}
		if req.Current == "" || req.Current != st.Version || !info.UpdateAvailable ||
			req.Channel != info.Channel || req.Target != info.LatestVersion || sameVersion(req.Current, req.Target) {
			return nil, stale
		}
		// Pin this invocation to the confirmed channel without changing settings.
		form := url.Values{"dev": {strconv.FormatBool(info.Channel == "dev")}}
		var job struct{ RunID string }
		if err := p.Do(ctx, "POST", "/server/updatePanel", form, &job); err != nil {
			return nil, err
		}
		if !updateID.MatchString(job.RunID) {
			return nil, errors.New("面板未返回有效的升级任务编号，请稍后核对实际版本")
		}
		return jsonObj{"accepted": true, "runId": job.RunID}, nil
	case "xray":
		versions, err := readXrayVersions(ctx, p)
		if err != nil {
			return nil, err
		}
		if !apply {
			result["xrayVersions"] = versions
			return result, nil
		}
		if req.Current == "" || req.Current != st.Xray.Version || sameVersion(req.Current, req.Target) ||
			!slices.Contains(versions, req.Target) {
			return nil, stale
		}
		if err := p.Do(ctx, "POST", "/server/installXray/"+req.Target, nil, nil); err != nil {
			return nil, err
		}
		return jsonObj{"accepted": true}, nil
	default:
		return nil, errors.New("请选择 3x-ui 面板或 Xray-core")
	}
}
