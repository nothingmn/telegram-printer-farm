package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/accessapi"
	"github.com/prusa3d/prusa-connect/sdk/routesapi"
	"github.com/prusa3d/prusa-connect/sdk/wirerpc"

	"github.com/nothingmn/telegram-printer-farm/internal/bot"
	"github.com/nothingmn/telegram-printer-farm/internal/store"
)

// allow is the host answering yes to every access question. A route that asks
// nothing never reaches it, which is what the mutating-route test is about.
type allow struct{ asked int }

func (a *allow) Call(_ context.Context, method wirerpc.Method, _ any) (json.RawMessage, error) {
	if method != accessapi.MethodCheck {
		return nil, os.ErrInvalid
	}

	a.asked++

	return json.RawMessage(`{"allowed":true}`), nil
}

// deny is the host answering no to every access question, which is a signed-in
// viewer: somebody who may look at this server and not configure this module. It
// keeps what it was asked, so a test can say the route asked about the caller.
type deny struct{ asked []accessapi.CheckParams }

func (d *deny) Call(_ context.Context, method wirerpc.Method, params any) (json.RawMessage, error) {
	if method != accessapi.MethodCheck {
		return nil, os.ErrInvalid
	}

	if check, ok := params.(accessapi.CheckParams); ok {
		d.asked = append(d.asked, check)
	}

	return json.RawMessage(`{"allowed":false}`), nil
}

// call sends one request through the module's own mux, with the principal the host
// would have resolved.
func call(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()

	return callAs(t, method, path, "user:someone", body)
}

// callAs is call for one named caller. The host's answer about a person is kept for
// thirty seconds, so a test about a viewer asks about somebody the other tests have
// never asked about.
func callAs(t *testing.T, method, path, principal, body string) *httptest.ResponseRecorder {
	t.Helper()

	request, err := routesapi.Request{
		Method:    method,
		Path:      path,
		Body:      []byte(body),
		Principal: principal,
	}.HTTP(context.Background())
	if err != nil {
		t.Fatalf("build the request: %v", err)
	}

	recorder := httptest.NewRecorder()
	routes().ServeHTTP(recorder, request)

	return recorder
}

// withStore installs one running module over a store in a temporary directory, with
// the host answering yes.
func withStore(t *testing.T) (*store.Store, string) {
	t.Helper()

	dir := t.TempDir()

	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}

	held := &app{store: st}
	running.Store(held)

	t.Cleanup(func() { running.Store(nil) })

	accessClient = accessapi.NewClient(&allow{})

	t.Cleanup(func() { accessClient = nil })

	return st, st.Path()
}

// TestTheStatusAnswerSurvivesAHalfBuiltModule is the defect a live install found: with
// no bot_token set, a module has no notifier, and the status route dereferenced it and
// panicked. A status request must be answered in every configuration the module can run
// in, so this holds the one that every fresh install starts in.
func TestTheStatusAnswerSurvivesAHalfBuiltModule(t *testing.T) {
	held := &app{}
	counts := held.notificationCounts()

	if sent, _ := counts["sent"].(int); sent != 0 {
		t.Fatalf("sent reads %v with no notifier", counts["sent"])
	}

	if skipped, _ := counts["skipped"].(int); skipped != 0 {
		t.Fatalf("skipped reads %v with no notifier", counts["skipped"])
	}
}

// TestASavedScreenDoesNotMakeAnAudience is the finding that refused the release:
// the module used to read every chat that held a saved screen at start-up and register
// it, so a member who had pressed /fleet in a private chat began receiving every
// notification in the farm after a restart. A chat is an audience because an admin
// bound it, and nothing else may make it one.
func TestASavedScreenDoesNotMakeAnAudience(t *testing.T) {
	st, _ := withStore(t)

	if err := st.Update(func(doc *store.Document) error {
		doc.SetView(store.View{ChatID: 105, MessageID: 11, Screen: store.ScreenFleet})

		return nil
	}); err != nil {
		t.Fatalf("save a view: %v", err)
	}

	// Opening the store and building the authorizer is what start-up does before it
	// serves anything, and it is where the old repair ran.
	_ = bot.NewAuthorizer(st, t.Logf)

	if chats := st.Doc().FarmChats(); len(chats) != 0 {
		t.Fatalf("a saved screen made %v an audience without an admin binding it", chats)
	}
}

// TestEveryDialIsDeclared is R3's mechanical half: a new place this module opens a
// connection must fail the build until somebody declares it in the manifest. The
// allow-list is a file, not a rule about files, because the answer to "may this
// dial" is the operator's approval and not a naming convention.
func TestEveryDialIsDeclared(t *testing.T) {
	// The only file that opens a connection today, and the egress entry it answers
	// to is the one below.
	allowed := map[string]bool{
		filepath.Join("internal", "telegram", "client.go"): true,
	}

	shapes := []string{"http.Client{", "http.NewRequest", "net.Dial", "net.DialUDP", ".Do("}

	var found []string

	err := filepath.WalkDir(".", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}

		if entry.IsDir() {
			if entry.Name() == ".git" || entry.Name() == ".core" || entry.Name() == "ui" {
				return fs.SkipDir
			}

			return nil
		}

		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}

		body, readErr := os.ReadFile(path)
		if readErr != nil {
			return nil
		}

		for _, shape := range shapes {
			if bytes.Contains(body, []byte(shape)) {
				found = append(found, path)

				break
			}
		}

		return nil
	})
	if err != nil {
		t.Fatalf("walk the tree: %v", err)
	}

	if len(found) == 0 {
		t.Fatalf("no dial site was found at all, so this test is not looking at the tree it thinks")
	}

	for _, path := range found {
		if !allowed[path] {
			t.Errorf("%s opens a connection and the manifest has no entry justified for it", path)
		}
	}

	manifest, err := os.ReadFile("module.yaml")
	if err != nil {
		t.Fatalf("read the manifest: %v", err)
	}

	if !bytes.Contains(manifest, []byte("host: api.telegram.org")) {
		t.Errorf("the client dials api.telegram.org and module.yaml declares no egress for that host")
	}

	if !bytes.Contains(manifest, []byte("ports: [443]")) {
		t.Errorf("module.yaml does not declare the port the client dials")
	}
}

// TestEveryRouteIsDeclaredInOpenAPI holds the table to the fragment the host serves.
// A path the code answers and the document does not is a route nobody can call.
func TestEveryRouteIsDeclaredInOpenAPI(t *testing.T) {
	var document struct {
		Paths map[string]map[string]any `json:"paths"`
	}

	if err := json.Unmarshal(openAPI, &document); err != nil {
		t.Fatalf("openapi.json does not parse: %v", err)
	}

	for _, held := range table() {
		operations, declared := document.Paths[held.pattern]
		if !declared {
			t.Fatalf("%s %s is served and openapi.json does not declare it", held.method, held.pattern)

			continue
		}

		if _, ok := operations[strings.ToLower(held.method)]; !ok {
			t.Fatalf("openapi.json declares %s without %s", held.pattern, held.method)
		}
	}

	for pattern := range document.Paths {
		found := false

		for _, held := range table() {
			if held.pattern == pattern {
				found = true
			}
		}

		if !found {
			t.Fatalf("openapi.json declares %s and nothing serves it", pattern)
		}
	}
}

// TestEveryMutatingRouteReachesAFileWrite is the rule that costs the most: a route
// that answers 2xx and never writes looks right until the next restart silently
// undoes it. Each one is followed here to the file, not to its name.
func TestEveryMutatingRouteReachesAFileWrite(t *testing.T) {
	cases := []struct {
		name   string
		method string
		path   string
		body   string
		before string
		after  string
	}{
		{"a person added", http.MethodPost, "/people", `{"id":42,"name":"Dana","role":"admin"}`, `"id": 42`, `"name": "Dana"`},
		{"a chat added", http.MethodPost, "/chats", `{"id":-1001234,"title":"the garage"}`, `-1001234`, `"the garage"`},
	}

	for _, held := range cases {
		t.Run(held.name, func(t *testing.T) {
			_, path := withStore(t)

			recorder := call(t, held.method, held.path, held.body)
			if recorder.Code != http.StatusCreated {
				t.Fatalf("%s %s answered %d: %s", held.method, held.path, recorder.Code, recorder.Body.String())
			}

			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read the document: %v", err)
			}

			if !strings.Contains(string(raw), held.before) {
				t.Fatalf("the document does not hold %s:\n%s", held.before, raw)
			}
		})
	}
}

// TestARemovalReachesAFileWrite is the delete half, and it proves the write is a
// write rather than a memo: the document is read back after the answer, rather than
// trusted from it.
//
// The person removed is not the only admin — that removal is refused, and its own
// test says so — so the farm here holds two admins and a member.
func TestARemovalReachesAFileWrite(t *testing.T) {
	st, path := withStore(t)

	now := time.Now()

	if err := st.Update(func(doc *store.Document) error {
		if err := doc.AddChat(store.Chat{ID: -1001234, Title: "the garage"}); err != nil {
			return err
		}

		for _, person := range []store.Person{
			{ID: 42, Name: "Dana", Role: store.RoleAdmin, AddedAt: now},
			{ID: 43, Name: "Robin", Role: store.RoleAdmin, AddedAt: now},
			{ID: 44, Name: "Sam", Role: store.RoleMember, AddedAt: now},
		} {
			if err := doc.AddPerson(person); err != nil {
				return err
			}
		}

		return nil
	}); err != nil {
		t.Fatalf("seed the document: %v", err)
	}

	if recorder := call(t, http.MethodDelete, "/people/43", ""); recorder.Code != http.StatusOK {
		t.Fatalf("DELETE /people/43 answered %d: %s", recorder.Code, recorder.Body.String())
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the document: %v", err)
	}

	document := string(raw)

	if strings.Contains(document, `"id": 43`) {
		t.Fatalf("the document still holds the person who was removed:\n%s", document)
	}

	if !strings.Contains(document, `"id": 42`) {
		t.Fatalf("removing one admin removed the other too:\n%s", document)
	}

	// Who removed whom, and when, is on disk beside the row that went.
	for _, want := range []string{`"person_id": 43`, `"removed_by": 0`, `"removals"`, `"at"`} {
		if !strings.Contains(document, want) {
			t.Fatalf("the document does not record the removal (%s):\n%s", want, document)
		}
	}

	if recorder := call(t, http.MethodDelete, "/chats/-1001234", ""); recorder.Code != http.StatusOK {
		t.Fatalf("DELETE /chats answered %d: %s", recorder.Code, recorder.Body.String())
	}

	raw, err = os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the document: %v", err)
	}

	if strings.Contains(string(raw), `-1001234`) {
		t.Fatalf("the chat was answered 200 and is still in the document:\n%s", raw)
	}
}

// TestAMemberIsRemovedWithOneAdminPresent is the case a real farm hits most often:
// removing a member is never blocked by the rule that keeps the last admin, because
// a member is not an admin.
func TestAMemberIsRemovedWithOneAdminPresent(t *testing.T) {
	st, path := withStore(t)

	now := time.Now()

	if err := st.Update(func(doc *store.Document) error {
		if err := doc.AddPerson(store.Person{ID: 42, Name: "Dana", Role: store.RoleAdmin, AddedAt: now}); err != nil {
			return err
		}

		return doc.AddPerson(store.Person{ID: 44, Name: "Sam", Role: store.RoleMember, AddedAt: now})
	}); err != nil {
		t.Fatalf("seed the document: %v", err)
	}

	recorder := call(t, http.MethodDelete, "/people/44", "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("removing a member with one admin present answered %d: %s", recorder.Code, recorder.Body.String())
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the document: %v", err)
	}

	if strings.Contains(string(raw), `"id": 44`) {
		t.Fatalf("the member is still in the document:\n%s", raw)
	}

	if !strings.Contains(string(raw), `"id": 42`) {
		t.Fatalf("the admin went with the member:\n%s", raw)
	}
}

// TestTheLastAdminCannotBeRemovedThroughTheRoute holds the guard itself: a farm
// whose only admin can be removed is a farm nobody can ever let anybody into again.
// The document is compared byte for byte, so "nothing was written" is a fact.
func TestTheLastAdminCannotBeRemovedThroughTheRoute(t *testing.T) {
	st, path := withStore(t)

	if err := st.Update(func(doc *store.Document) error {
		return doc.AddPerson(store.Person{ID: 42, Name: "Dana", Role: store.RoleAdmin})
	}); err != nil {
		t.Fatalf("seed the document: %v", err)
	}

	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the document: %v", err)
	}

	recorder := call(t, http.MethodDelete, "/people/42", "")
	if recorder.Code != http.StatusConflict {
		t.Fatalf("removing the last admin answered %d, want %d: %s",
			recorder.Code, http.StatusConflict, recorder.Body.String())
	}

	var problem struct {
		Code string `json:"code"`
	}

	if err := json.Unmarshal(recorder.Body.Bytes(), &problem); err != nil {
		t.Fatalf("the refusal is not JSON: %v", err)
	}

	if want := LastAdmin.Code().String(); problem.Code != want {
		t.Fatalf("the refusal carries %q, want %q", problem.Code, want)
	}

	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the document: %v", err)
	}

	if !bytes.Equal(before, after) {
		t.Fatalf("a refused removal wrote the document anyway:\nbefore:\n%s\nafter:\n%s", before, after)
	}

	if !st.Doc().IsAdmin(42) {
		t.Fatal("the last admin was removed from the running document")
	}
}

// TestARouteWithNoCallerIsRefused is the review's second finding: a mutating route
// that never asks who is calling. The answer is by code, so a caller can check it.
func TestARouteWithNoCallerIsRefused(t *testing.T) {
	st, path := withStore(t)

	request := httptest.NewRequest(http.MethodPost, "/people", strings.NewReader(`{"id":42}`))
	recorder := httptest.NewRecorder()
	routes().ServeHTTP(recorder, request)

	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("a write with no caller answered %d, want %d", recorder.Code, http.StatusUnauthorized)
	}

	raw, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read the document: %v", err)
	}

	if strings.Contains(string(raw), "42") {
		t.Fatalf("a refused write reached the document: %s", raw)
	}

	if st.Doc().Allowed(42) {
		t.Fatal("a refused write reached the running document")
	}
}

// TestAPathThisModuleDoesNotServeIsRefusedByCode is the refusal half. A client
// branches on the code, so the test reads the code and not the sentence.
func TestAPathThisModuleDoesNotServeIsRefusedByCode(t *testing.T) {
	recorder := call(t, http.MethodGet, "/nothing-here", "")

	if recorder.Code != http.StatusNotFound {
		t.Fatalf("an unserved path answered %d, want %d", recorder.Code, http.StatusNotFound)
	}

	if got := recorder.Header().Get("Content-Type"); got != "application/problem+json" {
		t.Fatalf("the refusal is %s, want application/problem+json", got)
	}

	var problem struct {
		Code   string            `json:"code"`
		Title  string            `json:"title"`
		Detail string            `json:"detail"`
		Params map[string]string `json:"params"`
	}

	if err := json.Unmarshal(recorder.Body.Bytes(), &problem); err != nil {
		t.Fatalf("the refusal is not JSON: %v", err)
	}

	if want := RouteNotFound.Code().String(); problem.Code != want {
		t.Fatalf("the refusal carries %q, want %q", problem.Code, want)
	}

	if problem.Title == "" || problem.Detail == "" {
		t.Fatalf("the refusal lost its English: title %q, detail %q", problem.Title, problem.Detail)
	}

	if problem.Params["path"] != "/nothing-here" {
		t.Fatalf("the refusal names the path %q, want /nothing-here", problem.Params["path"])
	}
}

// TestAViewerReadsNoAllowlist is the review finding: GET /status, /people and
// /chats were answered for any signed-in person. An allowlist of Telegram ids, names
// and usernames is who has been let into a farm and who is waiting at the door — not
// printer telemetry — and it is the same record configure_resource already guards. A
// viewer is refused, and the refusal writes nothing.
func TestAViewerReadsNoAllowlist(t *testing.T) {
	st, path := withStore(t)

	now := time.Now()

	if err := st.Update(func(doc *store.Document) error {
		if err := doc.AddChat(store.Chat{ID: -1001234, Title: "the garage"}); err != nil {
			return err
		}

		return doc.AddPerson(store.Person{ID: 42, Name: "Dana", Role: store.RoleAdmin, AddedAt: now})
	}); err != nil {
		t.Fatalf("seed the document: %v", err)
	}

	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the document: %v", err)
	}

	denier := &deny{}
	accessClient = accessapi.NewClient(denier)

	for _, route := range []string{"/status", "/people", "/chats"} {
		recorder := callAs(t, http.MethodGet, route, "user:viewer", "")

		if recorder.Code != http.StatusForbidden {
			t.Fatalf("GET %s answered %d for a viewer, want %d: %s",
				route, recorder.Code, http.StatusForbidden, recorder.Body.String())
		}

		var problem struct {
			Code   string `json:"code"`
			Detail string `json:"detail"`
		}

		if err := json.Unmarshal(recorder.Body.Bytes(), &problem); err != nil {
			t.Fatalf("the refusal of %s is not JSON: %v", route, err)
		}

		if want := Denied.Code().String(); problem.Code != want {
			t.Fatalf("the refusal of %s carries %q, want %q", route, problem.Code, want)
		}

		// What a viewer must not learn is in the answer, not only in the status: a
		// 403 that carried the list would be a refusal in name.
		for _, forbidden := range []string{`"people"`, `"chats"`, `"printers"`, "Dana", "-1001234"} {
			if strings.Contains(recorder.Body.String(), forbidden) {
				t.Fatalf("the refusal of %s carries %s: %s", route, forbidden, recorder.Body.String())
			}
		}
	}

	// The kept answer is what makes one question enough for three routes, so the test
	// says what was asked rather than how often.
	if len(denier.asked) == 0 {
		t.Fatal("no route asked the host whether a viewer may configure this module")
	}

	for _, check := range denier.asked {
		if check.Subject != "user:viewer" || check.Action != actionConfigureResource {
			t.Fatalf("the route asked %+v, want configure_resource about the caller", check)
		}
	}

	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the document: %v", err)
	}

	if !bytes.Equal(before, after) {
		t.Fatalf("a refused read wrote the document:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// TestTheManifestPublishesTheCodesDefaults holds module.yaml and this code to one
// default each. An operator reads the manifest to learn what a setting does when
// they write nothing, so a manifest that publishes a different answer is a document
// that lies.
func TestTheManifestPublishesTheCodesDefaults(t *testing.T) {
	manifest := manifestText(t)

	for _, declared := range []string{
		`default: "` + defaultFarmName + `"`,
		`default: "` + defaultReadEvery + `"`,
		`default: "` + defaultAdminID + `"`,
	} {
		if !strings.Contains(manifest, declared) {
			t.Fatalf("module.yaml does not declare %s", declared)
		}
	}

	if !strings.Contains(manifest, "version: "+string(release)) {
		t.Fatalf("module.yaml does not publish version %s", release)
	}
}

// TestTheManifestAsksForOperateBecauseAVerbExists is the honesty rule the review
// reads hardest: a permission nothing consumes is a false statement at install, and
// a verb sent without one is a module acting outside its declaration.
func TestTheManifestAsksForOperateBecauseAVerbExists(t *testing.T) {
	manifest := manifestText(t)

	if !strings.Contains(manifest, "- operate") {
		t.Fatal("module.yaml does not ask for operate, and this module sends pause_print, resume_print, stop_print and reset_printer")
	}

	if !strings.Contains(manifest, "- observe") {
		t.Fatal("module.yaml does not ask for observe, and this module reads the fleet and follows the bus")
	}
}

// TestTheDeclaredEgressIsTheOneTheClientDials holds the disclosure to the code.
func TestTheDeclaredEgressIsTheOneTheClientDials(t *testing.T) {
	manifest := manifestText(t)

	if !strings.Contains(manifest, "host: api.telegram.org") {
		t.Fatal("module.yaml does not declare api.telegram.org")
	}

	if !strings.Contains(manifest, "ports: [443]") {
		t.Fatal("module.yaml does not declare 443")
	}
}

// TestNoSettingIsReadFromTheEnvironment keeps every setting in the manifest. A
// setting read from the environment is one an operator cannot find in the manifest,
// cannot see on the settings pane, and cannot set through the API.
func TestNoSettingIsReadFromTheEnvironment(t *testing.T) {
	for _, file := range []string{"main.go", "api.go", "settings.go"} {
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}

		if strings.Contains(string(source), "os.Getenv") {
			t.Fatalf("%s reads an environment variable. Declare the setting in module.yaml instead", file)
		}
	}
}

// TestTheSettingsRefuseWhatTheyCannotRunOn is the configure refusal: a bad value
// stops the start rather than running on a default the operator did not choose.
func TestTheSettingsRefuseWhatTheyCannotRunOn(t *testing.T) {
	cases := []struct {
		name string
		sent Settings
		want string
	}{
		{"a read interval with no unit", Settings{ReadEvery: "15"}, "read_every"},
		{"a read interval under the floor", Settings{ReadEvery: "1s"}, "read_every"},
		{"an admin that is not a number", Settings{AdminUserID: "dana"}, "admin_user_id"},
		{"an admin of zero", Settings{AdminUserID: "0"}, "admin_user_id"},
		{"a token with white space in it", Settings{BotToken: "1:aa bb"}, "bot_token"},
		{"a token that is not a token", Settings{BotToken: "my-bot"}, "bot_token"},
		{"a token carrying a quote", Settings{BotToken: `1:"abc`}, "bot_token"},
		{"a token carrying an angle bracket", Settings{BotToken: "1:<abc>"}, "bot_token"},
		{"a token carrying a percent sign", Settings{BotToken: "1:ab%c"}, "bot_token"},
		{"a farm name too long", Settings{FarmName: strings.Repeat("a", maxFarmName+1)}, "farm_name"},
	}

	for _, held := range cases {
		t.Run(held.name, func(t *testing.T) {
			err := held.sent.withDefaults().check()
			if err == nil {
				t.Fatalf("%+v was accepted", held.sent)
			}

			if !strings.Contains(err.Error(), held.want) {
				t.Fatalf("the refusal reads %q and does not name %q", err, held.want)
			}
		})
	}
}

// TestTheDefaultsAreValid keeps the shipped defaults runnable, so a first install
// with nothing typed starts rather than refusing itself.
func TestTheDefaultsAreValid(t *testing.T) {
	sent := Settings{}.withDefaults()

	if err := sent.check(); err != nil {
		t.Fatalf("the defaults refuse to start: %v", err)
	}

	if sent.botOn() {
		t.Fatal("the defaults switch the bot on with no token")
	}

	if id, err := sent.admin(); err != nil || id != 0 {
		t.Fatalf("the default admin reads %d (%v), want none", id, err)
	}
}

// manifestText is module.yaml as written.
func manifestText(t *testing.T) string {
	t.Helper()

	raw, err := os.ReadFile("module.yaml")
	if err != nil {
		t.Fatalf("read module.yaml: %v", err)
	}

	return string(raw)
}

// TestTheManifestAndTheProcessAgreeOnTheVersion is the check the host makes at every start: it compares
// the version in module.yaml with the one the process reports at handshake as an exact string, and a
// mismatch installs and then never starts. Nothing read the two together until this test existed.
func TestTheManifestAndTheProcessAgreeOnTheVersion(t *testing.T) {
	declared, err := os.ReadFile("module.yaml")
	if err != nil {
		t.Fatalf("module.yaml: %v", err)
	}

	version := ""

	for _, line := range strings.Split(string(declared), "\n") {
		if after, found := strings.CutPrefix(strings.TrimSpace(line), "version:"); found {
			version = strings.TrimSpace(after)

			break
		}
	}

	if version == "" {
		t.Fatal("module.yaml declares no version")
	}

	if got := string(release); got != version {
		t.Fatalf("module.yaml says %q and the process reports %q, and the host refuses to start that", version, got)
	}
}

// TestAModuleWithNoDataDirectoryGivesTheRunnerNoOffsets is the panic Prusa's review found: a nil
// *store.Store assigned to the Offsets interface is not a nil interface, and the runner called it.
func TestAModuleWithNoDataDirectoryGivesTheRunnerNoOffsets(t *testing.T) {
	if held := offsetsOf(nil); held != nil {
		t.Fatalf("a module with no store handed the runner a %T that is not nil", held)
	}
}
