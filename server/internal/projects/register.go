package projects

import (
	"context"
	"errors"
	"fmt"
	"io"
	"issue-desk-intake/server/internal/auth"
	"issue-desk-intake/server/internal/contract"
	"issue-desk-intake/server/internal/fleet"
	"issue-desk-intake/server/internal/gitea"
	"net"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"syscall"
)

var reservedRepoSuffix = regexp.MustCompile(`(?i)\.(git|wiki|rss|atom)$`)

func validRepoSegment(part string) bool {
	return repoName.MatchString(part) && size(part) <= 100 && part != "." && part != ".." && part != "-"
}

func giteaRepoRoute(owner, name string) (string, error) {
	if !validRepoSegment(owner) || !validRepoSegment(name) || reservedRepoSuffix.MatchString(name) {
		return "", problem(400, "リポジトリ名は owner/name の形式で指定してください。")
	}
	return "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name), nil
}

// parseRegisterRequest は既存リポジトリ登録の入力を検査し、正規化した登録仕様を返す。
func parseRegisterRequest(data Object) (Object, error) {
	if p := contract.OnlyKeys(data, "repository", "placement", "displayName", "description", "testCommand", "setupCommand", "autoMerge", "autoDeploy"); p != nil {
		return nil, p
	}
	full := strings.TrimSpace(fleet.Text(data["repository"]))
	owner, name, ok := strings.Cut(full, "/")
	if !ok || strings.Contains(name, "/") || !validRepoSegment(owner) || !validRepoSegment(name) || reservedRepoSuffix.MatchString(name) || !fleet.ValidRepo(full) {
		return nil, problem(400, "リポジトリ名は owner/name の形式で指定してください。")
	}
	placement := strings.TrimSpace(fleet.Text(data["placement"]))
	if !fleet.ValidHost(placement) {
		return nil, problem(400, "配置先のPC名が不正です。")
	}
	displayName := name
	displayNameExplicit := false
	if raw, exists := data["displayName"]; exists && raw != nil {
		text, ok := raw.(string)
		if !ok {
			return nil, problem(400, "表示名が不正です。")
		}
		text = strings.TrimSpace(text)
		if text == "" || size(text) > 100 {
			return nil, problem(400, "表示名は100文字以内で入力してください。")
		}
		displayName = text
		displayNameExplicit = true
	}
	desc := strings.TrimSpace(fleet.Text(data["description"]))
	if desc == "" || size(desc) > 4000 {
		return nil, problem(400, "説明は4000文字以内で入力してください。")
	}
	if !command(data["testCommand"]) {
		return nil, problem(400, "固定テストのコマンドが不正です。")
	}
	var setupCmd any
	if raw, exists := data["setupCommand"]; exists && raw != nil {
		if !command(raw) {
			return nil, problem(400, "準備コマンドが不正です。")
		}
		setupCmd = cloneList(raw)
	}
	autoMerge, ok := data["autoMerge"].(bool)
	if !ok {
		return nil, problem(400, "autoMergeを指定してください。")
	}
	autoDeploy, ok := data["autoDeploy"].(bool)
	if !ok {
		return nil, problem(400, "autoDeployを指定してください。")
	}
	if placement == "nas" {
		if autoDeploy {
			return nil, problem(400, "NASは自動デプロイ無効で指定してください。")
		}
		if setupCmd != nil {
			return nil, problem(400, "NASでは準備コマンドを指定しません。")
		}
	}
	return Object{
		"repository":          full,
		"owner":               owner,
		"name":                name,
		"displayName":         displayName,
		"displayNameExplicit": displayNameExplicit,
		"description":         desc,
		"placement":           placement,
		"testCommand":         cloneList(data["testCommand"]),
		"setupCommand":        setupCmd,
		"autoMerge":           autoMerge,
		"autoDeploy":          autoDeploy,
	}, nil
}

func cloneList(v any) []any {
	src := fleet.List(v)
	out := make([]any, len(src))
	copy(out, src)
	return out
}

func registrationEntryFromSpec(reg Object) Object {
	summary := ""
	for _, line := range strings.Split(fleet.Text(reg["description"]), "\n") {
		if strings.TrimSpace(line) != "" {
			summary = strings.TrimSpace(line)
			break
		}
	}
	r := []rune(summary)
	if len(r) > 200 {
		summary = string(r[:200])
	}
	displayName := fleet.Text(reg["displayName"])
	if displayName == "" {
		displayName = fleet.Text(reg["name"])
	}
	v := Object{
		"name":        fleet.Text(reg["repository"]),
		"displayName": displayName,
		"description": summary,
		"autoMerge":   reg["autoMerge"],
		"autoDeploy":  reg["autoDeploy"],
		"testCommand": reg["testCommand"],
	}
	if reg["setupCommand"] != nil {
		v["setupCommand"] = reg["setupCommand"]
	}
	return v
}

func recordRepository(p Object, defaultOwner string) string {
	if p["mode"] == "register" {
		return fleet.Text(fleet.ObjectOrEmpty(p["registration"])["repository"])
	}
	c := fleet.ObjectOrEmpty(p["creation"])
	steps := fleet.ObjectOrEmpty(c["steps"])
	for _, raw := range []any{
		fleet.ObjectOrEmpty(steps["registered"])["name"],
		fleet.ObjectOrEmpty(steps["requested"])["name"],
		c["repo"],
		p["repo"],
	} {
		if s := strings.TrimSpace(fleet.Text(raw)); strings.Contains(s, "/") {
			return s
		}
		if m := fleet.Object(raw); m != nil {
			for _, k := range []string{"full_name", "repository", "name"} {
				if s := strings.TrimSpace(fleet.Text(m[k])); strings.Contains(s, "/") {
					return s
				}
			}
		}
	}
	d := fleet.ObjectOrEmpty(p["definition"])
	name := strings.TrimSpace(fleet.Text(d["name"]))
	if name != "" && defaultOwner != "" {
		return defaultOwner + "/" + name
	}
	return ""
}

func hasRecordedRepo(v any) bool {
	if v == nil {
		return false
	}
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s) != ""
	}
	if m := fleet.Object(v); m != nil {
		return len(m) > 0
	}
	return true
}

func hasCreationProgress(p Object) bool {
	c := fleet.ObjectOrEmpty(p["creation"])
	if len(fleet.ObjectOrEmpty(c["steps"])) > 0 {
		return true
	}
	return hasRecordedRepo(c["repo"]) || hasRecordedRepo(p["repo"])
}

func registerSteps(p Object) Object {
	return fleet.ObjectOrEmpty(fleet.ObjectOrEmpty(p["creation"])["steps"])
}

func hasRegisterProgress(p Object) bool {
	return len(registerSteps(p)) > 0
}

func parseCanonicalRepoName(canonical string) (owner, name string, ok bool) {
	canonical = strings.TrimSpace(canonical)
	if canonical == "" {
		return "", "", false
	}
	owner, name, ok = strings.Cut(canonical, "/")
	if !ok || strings.Contains(name, "/") || !validRepoSegment(owner) || !validRepoSegment(name) || reservedRepoSuffix.MatchString(name) || !fleet.ValidRepo(canonical) {
		return "", "", false
	}
	return owner, name, true
}

func isExplicitDisplayName(reg Object) bool {
	if explicit, ok := reg["displayNameExplicit"].(bool); ok {
		return explicit
	}
	displayName := fleet.Text(reg["displayName"])
	return displayName != "" && displayName != fleet.Text(reg["name"])
}

func canonicalRegisterSpec(reg, repo Object) (Object, error) {
	canonical := strings.TrimSpace(fleet.Text(repo["full_name"]))
	if canonical == "" {
		return reg, nil
	}
	owner, name, ok := parseCanonicalRepoName(canonical)
	if !ok {
		return nil, problem(502, "Gitea でリポジトリの存在を確認できません。")
	}
	out := clone(reg)
	out["repository"] = owner + "/" + name
	out["owner"] = owner
	out["name"] = name
	if !isExplicitDisplayName(out) {
		out["displayName"] = name
	}
	return out, nil
}

func mergeRegisterSpec(saved any, incoming Object, hasCanonicalName bool) Object {
	out := clone(incoming)
	if hasCanonicalName {
		return out
	}
	prev := fleet.ObjectOrEmpty(saved)
	prevRepo := strings.TrimSpace(fleet.Text(prev["repository"]))
	prevOwner := strings.TrimSpace(fleet.Text(prev["owner"]))
	prevName := strings.TrimSpace(fleet.Text(prev["name"]))
	if prevRepo != "" && prevOwner != "" && prevName != "" && strings.EqualFold(prevRepo, fleet.Text(out["repository"])) {
		out["repository"] = prevRepo
		out["owner"] = prevOwner
		out["name"] = prevName
		if !isExplicitDisplayName(out) {
			out["displayName"] = prevName
		}
	}
	return out
}

func sameRegisterSpec(saved any, incoming Object) bool {
	a := clone(fleet.ObjectOrEmpty(saved))
	b := clone(incoming)
	if !strings.EqualFold(fleet.Text(a["repository"]), fleet.Text(b["repository"])) ||
		!strings.EqualFold(fleet.Text(a["owner"]), fleet.Text(b["owner"])) ||
		!strings.EqualFold(fleet.Text(a["name"]), fleet.Text(b["name"])) {
		return false
	}
	b["repository"] = a["repository"]
	b["owner"] = a["owner"]
	b["name"] = a["name"]
	if !isExplicitDisplayName(b) {
		b["displayName"] = a["name"]
	}
	delete(a, "displayNameExplicit")
	delete(b, "displayNameExplicit")
	return reflect.DeepEqual(a, b)
}

func (s *Service) isRegisteredRepository(full string) bool {
	if s.o.Repositories == nil {
		return false
	}
	for _, existing := range s.o.Repositories() {
		if strings.EqualFold(existing, full) {
			return true
		}
	}
	return false
}

func registrationMerged(steps, reg Object) bool {
	if steps["placementReady"] != nil {
		return true
	}
	if reg["placement"] == "nas" {
		if fleet.ObjectOrEmpty(steps["pull"])["skipped"] == true {
			return true
		}
		return steps["merged"] != nil
	}
	if fleet.ObjectOrEmpty(steps["assignPull"])["skipped"] == true {
		return true
	}
	return fleet.ObjectOrEmpty(steps["assignMerge"])["merged"] == true
}

func registerWaitingMessage(steps, reg Object) string {
	if registrationMerged(steps, reg) && reg["placement"] == "nas" {
		return "担当表へのNASの反映を待っています。"
	}
	return "担当表PRのマージを待っています。"
}

func (s *Service) registerConflictReason(records []Object, full, excludeID string, checkRegisteredList bool) string {
	for _, existing := range records {
		if excludeID != "" && fleet.Text(existing["id"]) == excludeID {
			continue
		}
		if !strings.EqualFold(recordRepository(existing, s.o.Owner), full) {
			continue
		}
		if existing["mode"] != "register" {
			existingID := fleet.Text(existing["id"])
			status := fleet.Text(existing["status"])
			if status == "registered" {
				return fmt.Sprintf("同じリポジトリは既に登録されています（作成記録 id=%s、状態=%s）。", existingID, status)
			}
			if hasCreationProgress(existing) {
				return fmt.Sprintf("同じリポジトリの作成記録（id=%s、状態=%s）があるため登録できません。", existingID, status)
			}
			if status == "creating" || status == "registering" {
				return fmt.Sprintf("同じリポジトリの作成が進行中です（id=%s、状態=%s）。", existingID, status)
			}
			continue
		}
		switch existing["status"] {
		case "registered":
			return "同じリポジトリは既に登録されています。"
		case "creating", "registering":
			return "同じリポジトリの登録が進行中です。"
		case "registration_failed", "registration_blocked":
			if excludeID != "" && hasRegisterProgress(existing) {
				return fmt.Sprintf("同じリポジトリの途中まで進んだ登録記録（id=%s、状態=%s）があるため登録できません。", fleet.Text(existing["id"]), fleet.Text(existing["status"]))
			}
		}
	}
	if checkRegisteredList && s.isRegisteredRepository(full) {
		return "同じリポジトリは既に登録されています。"
	}
	return ""
}

func (s *Service) checkRegisterConflict(ctx context.Context, full, excludeID string, checkRegisteredList bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	records, err := s.all(ctx)
	if err != nil {
		return err
	}
	if reason := s.registerConflictReason(records, full, excludeID, checkRegisteredList); reason != "" {
		return block(reason)
	}
	return nil
}

func (s *Service) findRegisterState(ctx context.Context, full string, reg Object) (Object, error) {
	records, err := s.all(ctx)
	if err != nil {
		return nil, err
	}
	var resumable Object
	for _, existing := range records {
		if existing["mode"] != "register" || !strings.EqualFold(recordRepository(existing, s.o.Owner), full) {
			continue
		}
		switch existing["status"] {
		case "registering":
			if resumable == nil || resumable["status"] != "registering" {
				resumable = existing
			}
		case "registration_failed", "registration_blocked":
			if resumable == nil || (resumable["status"] != "registering" && !hasRegisterProgress(resumable) && hasRegisterProgress(existing)) {
				resumable = existing
			}
		}
	}
	excludeID := ""
	checkRegisteredList := true
	if resumable != nil {
		excludeID = fleet.Text(resumable["id"])
		checkRegisteredList = !hasRegisterProgress(resumable)
	}
	if reason := s.registerConflictReason(records, full, excludeID, checkRegisteredList); reason != "" {
		return nil, problem(409, reason)
	}
	if resumable != nil {
		id := fleet.Text(resumable["id"])
		progress := hasRegisterProgress(resumable)
		if resumable["status"] == "registering" {
			if s.running[id] || !sameRegisterSpec(resumable["registration"], reg) {
				return nil, problem(409, "同じリポジトリの登録が進行中です。")
			}
			return resumable, nil
		}
		if progress && !sameRegisterSpec(resumable["registration"], reg) {
			return nil, problem(409, "途中まで進んだ登録を再開するには同じ内容で再送してください。")
		}
		return resumable, nil
	}
	return nil, nil
}

// register は Gitea に既にあるリポジトリを担当表と配置へ登録する処理を受け付ける。
// 相談・同意・リポジトリ作成は行わない。重複するリポジトリは Gitea の確認より先に 409 で断る。
// 途中まで進んだ失敗・停止記録や、マージ・NAS反映待ちの記録に同じリポジトリが再送されたときは、
// 同じ記録を使って反映済みの段を飛ばして続きから再開する。
func (s *Service) register(ctx context.Context, data Object, principal auth.Principal) (Object, error) {
	reg, err := parseRegisterRequest(data)
	if err != nil {
		return nil, err
	}
	full := fleet.Text(reg["repository"])
	s.mu.Lock()
	available := s.creatable()
	var existing Object
	var stateErr error
	if available {
		existing, stateErr = s.findRegisterState(ctx, full, reg)
	}
	s.mu.Unlock()
	if !available {
		return nil, problem(503, "プロジェクトの登録先が設定されていません。")
	}
	if stateErr != nil {
		return nil, stateErr
	}
	hasCanonicalName := false
	skippedGiteaCheck := false
	if existing == nil || !hasRegisterProgress(existing) {
		route, err := giteaRepoRoute(fleet.Text(reg["owner"]), fleet.Text(reg["name"]))
		if err != nil {
			return nil, err
		}
		repo, err := s.optional(ctx, route)
		if err != nil {
			contract.LogFailure("リポジトリの存在確認 "+full, err)
			if existing != nil && existing["status"] == "registering" && isTransientGiteaCheckError(err) {
				skippedGiteaCheck = true
			} else {
				return nil, problem(502, "Gitea でリポジトリの存在を確認できません。")
			}
		} else {
			if repo == nil {
				return nil, problem(404, "指定したリポジトリが Gitea に存在しません。")
			}
			hasCanonicalName = strings.TrimSpace(fleet.Text(repo["full_name"])) != ""
			reg, err = canonicalRegisterSpec(reg, repo)
			if err != nil {
				return nil, err
			}
			full = fleet.Text(reg["repository"])
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.creatable() {
		return nil, problem(503, "プロジェクトの登録先が設定されていません。")
	}
	existing, err = s.findRegisterState(ctx, full, reg)
	if err != nil {
		return nil, err
	}
	if skippedGiteaCheck && (existing == nil || existing["status"] != "registering") {
		return nil, problem(502, "Gitea でリポジトリの存在を確認できません。")
	}
	now := s.now()
	var p Object
	resumed := existing != nil
	if existing != nil {
		p = existing
		if !hasRegisterProgress(p) {
			if !skippedGiteaCheck {
				merged := mergeRegisterSpec(p["registration"], reg, hasCanonicalName)
				p["title"] = fleet.Text(merged["repository"])
				p["registration"] = merged
			}
			p["requestedBy"] = Object{"via": "strategy-officer", "pc": principal.Name, "at": now}
		}
	} else {
		p = Object{
			"id":           uuid(),
			"mode":         "register",
			"title":        full,
			"status":       "registering",
			"messages":     []any{},
			"questions":    []any{},
			"definition":   nil,
			"fingerprint":  nil,
			"approval":     nil,
			"registration": reg,
			"requestedBy":  Object{"via": "strategy-officer", "pc": principal.Name, "at": now},
			"creation":     Object{"steps": Object{}, "startedAt": now, "error": nil, "reason": nil, "waiting": nil},
			"revision":     0,
			"createdAt":    now,
		}
	}
	if err := s.startRegister(ctx, p, resumed); err != nil {
		return nil, err
	}
	return s.present(p), nil
}

func (s *Service) shouldRetryFailedMerge(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.retryFailedMerge[id]
}

func (s *Service) startRegister(ctx context.Context, p Object, retryFailedMerge bool) error {
	if p["status"] == "registered" || s.running[fleet.Text(p["id"])] {
		return nil
	}
	if p["mode"] != "register" || p["registration"] == nil {
		return problem(409, "登録内容がありません。")
	}
	if !s.creatable() {
		return problem(503, "プロジェクトの登録先が設定されていません。")
	}
	switch p["status"] {
	case "registering", "registration_failed", "registration_blocked":
	default:
		return problem(409, "現在リポジトリを登録できません。")
	}
	execution, release, e := s.acquire(ctx)
	if e != nil {
		return e
	}
	launched := false
	defer func() {
		if !launched {
			release()
		}
	}()
	c := fleet.ObjectOrEmpty(p["creation"])
	if c["steps"] == nil {
		c["steps"] = Object{}
	}
	if c["startedAt"] == nil {
		c["startedAt"] = s.now()
	}
	if p["status"] != "registering" {
		c["waiting"] = nil
	}
	c["error"] = nil
	c["reason"] = nil
	p["creation"] = c
	p["status"] = "registering"
	revision(p)
	if e := s.save(ctx, p); e != nil {
		return e
	}
	id := fleet.Text(p["id"])
	if s.retryFailedMerge == nil {
		s.retryFailedMerge = map[string]bool{}
	}
	s.retryFailedMerge[id] = retryFailedMerge
	launched = true
	s.launchTask(id, "register", execution, func() error { return s.registerRepository(execution, id) }, release)
	return nil
}

func (s *Service) setRegisterWaiting(ctx context.Context, id, message string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, e := s.load(ctx, id)
	if e != nil {
		return e
	}
	if p["mode"] != "register" || p["status"] != "registering" {
		return nil
	}
	c := fleet.ObjectOrEmpty(p["creation"])
	if fleet.Text(c["waiting"]) == message {
		return nil
	}
	c["waiting"] = message
	p["creation"] = c
	revision(p)
	return s.save(ctx, p)
}

func (s *Service) finishRegister(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, e := s.load(ctx, id)
	if e != nil {
		return e
	}
	p["status"] = "registered"
	c := fleet.ObjectOrEmpty(p["creation"])
	c["waiting"] = nil
	c["error"] = nil
	c["reason"] = nil
	c["finishedAt"] = s.now()
	p["creation"] = c
	revision(p)
	return s.save(ctx, p)
}

func isTransientGiteaCheckError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	var ge *gitea.Error
	if errors.As(err, &ge) && ge != nil && ge.TooLarge {
		return false
	}
	var p *contract.Problem
	if errors.As(err, &p) && p != nil && p.Status == 503 {
		return true
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) {
		return true
	}
	if ge != nil {
		if ge.DialRefused {
			return true
		}
		switch ge.Status {
		case 0, 408, 429, 500, 502, 503, 504:
			return true
		}
	}
	return false
}

func (s *Service) ensureRegisterRepoExists(ctx context.Context, reg Object) (string, bool, error) {
	route, e := giteaRepoRoute(fleet.Text(reg["owner"]), fleet.Text(reg["name"]))
	if e != nil {
		return "", false, block("リポジトリ名が不正なため、登録を停止しました。")
	}
	repo, e := s.optional(ctx, route)
	if e != nil {
		if isTransientGiteaCheckError(e) {
			contract.LogFailure("リポジトリの存在確認 "+fleet.Text(reg["repository"]), e)
			return "", false, nil
		}
		if errors.Is(e, context.Canceled) {
			return "", false, e
		}
		contract.LogFailure("リポジトリの存在確認 "+fleet.Text(reg["repository"]), e)
		return "", false, block("Gitea でリポジトリの存在を確認できないため、登録を停止しました。")
	}
	if repo == nil {
		return "", false, block("指定したリポジトリが Gitea に存在しません。")
	}
	canonical := strings.TrimSpace(fleet.Text(repo["full_name"]))
	if canonical != "" {
		owner, name, ok := parseCanonicalRepoName(canonical)
		if !ok {
			return "", false, block("Gitea から取得したリポジトリ名が不正なため、登録を停止しました。")
		}
		canonical = owner + "/" + name
	}
	return canonical, true, nil
}

func (s *Service) canonicalizeRegisterRecord(ctx context.Context, id, canonical string) (Object, error) {
	owner, name, ok := parseCanonicalRepoName(canonical)
	if !ok {
		return nil, block("Gitea から取得したリポジトリ名が不正なため、登録を停止しました。")
	}
	canonical = owner + "/" + name
	s.mu.Lock()
	defer s.mu.Unlock()
	p, e := s.load(ctx, id)
	if e != nil {
		return nil, e
	}
	if p["mode"] != "register" || p["status"] != "registering" || p["registration"] == nil {
		return nil, block("登録開始後に登録内容が変更されたため停止しました。")
	}
	if hasRegisterProgress(p) {
		if fleet.Text(fleet.ObjectOrEmpty(p["registration"])["repository"]) != canonical {
			return nil, block("Gitea 上のリポジトリ名が記録と一致しないため、登録を停止しました。")
		}
		return p, nil
	}
	records, e := s.all(ctx)
	if e != nil {
		return nil, e
	}
	if reason := s.registerConflictReason(records, canonical, id, true); reason != "" {
		return nil, block(reason)
	}
	reg := clone(fleet.ObjectOrEmpty(p["registration"]))
	reg["repository"] = canonical
	reg["owner"] = owner
	reg["name"] = name
	if fleet.Text(reg["displayName"]) == "" || !isExplicitDisplayName(reg) {
		reg["displayName"] = name
	}
	p["title"] = canonical
	p["registration"] = reg
	revision(p)
	if e := s.save(ctx, p); e != nil {
		return nil, e
	}
	return p, nil
}

func (s *Service) registerRepository(ctx context.Context, id string) error {
	p, e := s.current(id)
	if e != nil {
		return e
	}
	reg := fleet.ObjectOrEmpty(p["registration"])
	full := fleet.Text(reg["repository"])
	steps := registerSteps(p)
	hasProgress := hasRegisterProgress(p)
	if !hasProgress {
		if e = s.checkRegisterConflict(ctx, full, id, true); e != nil {
			return e
		}
	}
	canonical, exists, e := s.ensureRegisterRepoExists(ctx, reg)
	if e != nil {
		return e
	}
	if !exists {
		return s.setRegisterWaiting(ctx, id, "Gitea でリポジトリの存在確認を再試行するまで待っています。")
	}
	if canonical != "" && (canonical != full || fleet.Text(p["title"]) != canonical || fleet.Text(reg["owner"])+"/"+fleet.Text(reg["name"]) != canonical) {
		if hasProgress {
			return block("Gitea 上のリポジトリ名が記録と一致しないため、登録を停止しました。")
		}
		updated, e := s.canonicalizeRegisterRecord(ctx, id, canonical)
		if e != nil {
			return e
		}
		p = updated
		reg = fleet.ObjectOrEmpty(p["registration"])
		full = fleet.Text(reg["repository"])
		steps = registerSteps(p)
		hasProgress = hasRegisterProgress(p)
	}
	if !hasProgress {
		if e = s.checkRegisterConflict(ctx, full, id, true); e != nil {
			return e
		}
	}
	entry := registrationEntryFromSpec(reg)
	if steps["registered"] != nil {
		return s.finishRegister(ctx, id)
	}
	ranRegistration := false
	if !registrationMerged(steps, reg) {
		if e = s.o.Preflight(ctx, reg, entry); e != nil {
			var b *blocked
			if errors.As(e, &b) {
				return b
			}
			return block("プロジェクトの登録先設定を検証できないため、登録を停止しました。")
		}
		ready, e := s.o.Registration(ctx, id, reg, entry)
		if e != nil {
			return e
		}
		if !ready {
			latest, loadErr := s.current(id)
			if loadErr != nil {
				return loadErr
			}
			return s.setRegisterWaiting(ctx, id, registerWaitingMessage(registerSteps(latest), reg))
		}
		ranRegistration = true
		if e = s.Mark(ctx, id, "placementReady", Object{"placement": reg["placement"]}); e != nil {
			return e
		}
		steps["placementReady"] = Object{"placement": reg["placement"]}
	}
	if reg["placement"] == "nas" && (s.o.Home == nil || s.o.Home(full) != "nas") {
		return s.setRegisterWaiting(ctx, id, "担当表へのNASの反映を待っています。")
	}
	if ranRegistration {
		canonical, exists, e := s.ensureRegisterRepoExists(ctx, reg)
		if e != nil {
			return e
		}
		if !exists {
			return s.setRegisterWaiting(ctx, id, "Gitea でリポジトリの存在確認を再試行するまで待っています。")
		}
		if canonical != "" && canonical != full {
			return block("Gitea 上のリポジトリ名が記録と一致しないため、登録を停止しました。")
		}
	}
	if _, e = s.current(id); e != nil {
		return e
	}
	if e = s.o.Registered(ctx, entry); e != nil {
		return e
	}
	if e = s.Mark(ctx, id, "registered", Object{"name": full}); e != nil {
		return e
	}
	return s.finishRegister(ctx, id)
}
