package permission

import (
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
)

// fakeConfirmer records every prompt and returns a scripted answer.
type fakeConfirmer struct {
	answer  bool
	prompts []string
	details []string
	calls   int
}

func (f *fakeConfirmer) confirm(prompt, detail string) bool {
	f.calls++
	f.prompts = append(f.prompts, prompt)
	f.details = append(f.details, detail)
	return f.answer
}

func req(tool string) Request {
	return Request{Tool: tool, Input: `{}`, Prompt: "approve " + tool + "?", Detail: "d"}
}

func TestAlwaysAllowNeverPrompts(t *testing.T) {
	p := AlwaysAllow{}
	if !p.Check(req("bash")) {
		t.Fatal("AlwaysAllow denied a tool call")
	}
	if p.Name() != "allow" {
		t.Errorf("Name = %q, want allow", p.Name())
	}
}

func TestAlwaysAskPromptsEveryTime(t *testing.T) {
	f := &fakeConfirmer{answer: true}
	p := AlwaysAsk{Confirm: f.confirm}
	for i := 0; i < 3; i++ {
		if !p.Check(req("bash")) {
			t.Fatalf("call %d denied", i)
		}
	}
	if f.calls != 3 {
		t.Errorf("confirm calls = %d, want 3", f.calls)
	}
	if !slices.Equal(f.prompts, []string{"approve bash?", "approve bash?", "approve bash?"}) {
		t.Errorf("prompts = %q", f.prompts)
	}
	if f.details[0] != "d" {
		t.Errorf("detail = %q, want d", f.details[0])
	}

	f.answer = false
	if p.Check(req("bash")) {
		t.Error("AlwaysAsk allowed after user said no")
	}
}

func TestInteractivePoliciesFailClosedWithoutConfirmer(t *testing.T) {
	if (AlwaysAsk{}).Check(req("bash")) {
		t.Error("AlwaysAsk without confirmer should deny")
	}
	if (AllowList{Names: []string{"read_file"}}).Check(req("bash")) {
		t.Error("AllowList without confirmer should deny unlisted tools")
	}
	if (&AskOnce{}).Check(req("bash")) {
		t.Error("AskOnce without confirmer should deny")
	}
	if (AllowList{Names: []string{"read_file"}}).Check(req("read_file")) != true {
		t.Error("AllowList should still allow listed tools without confirmer")
	}
}

func TestAllowListAutoAllowsOnlyListed(t *testing.T) {
	f := &fakeConfirmer{answer: true}
	p := AllowList{Names: []string{"read_file", "write_file"}, Confirm: f.confirm}

	if !p.Check(req("read_file")) || !p.Check(req("write_file")) {
		t.Fatal("listed tools should be allowed")
	}
	if f.calls != 0 {
		t.Errorf("confirm calls for allowlisted tools = %d, want 0", f.calls)
	}
	if !p.Check(req("bash")) {
		t.Error("unlisted tool should go to the confirmer (answer yes)")
	}
	if f.calls != 1 {
		t.Errorf("confirm calls = %d, want 1", f.calls)
	}
	if got, want := p.Name(), "allowlist[read_file,write_file]"; got != want {
		t.Errorf("Name = %q, want %q", got, want)
	}
}

func TestAskOnceRemembersApprovalsOnly(t *testing.T) {
	f := &fakeConfirmer{answer: true}
	p := NewAskOnce(f.confirm)

	if !p.Check(req("bash")) {
		t.Fatal("first bash call should be approved")
	}
	if !p.Check(req("bash")) {
		t.Fatal("second bash call should use the remembered approval")
	}
	if f.calls != 1 {
		t.Errorf("confirm calls for repeated bash = %d, want 1", f.calls)
	}
	if !p.Check(req("write_file")) {
		t.Error("a different tool should be allowed after prompting")
	}
	if f.calls != 2 {
		t.Errorf("confirm calls after second tool = %d, want 2", f.calls)
	}

	// A denial is not remembered: the next call asks again.
	f.answer = false
	if p.Check(req("read_file")) {
		t.Error("denied read_file should not be allowed")
	}
	f.answer = true
	if !p.Check(req("read_file")) {
		t.Error("read_file should be allowed once the user approves it")
	}
	if f.calls != 4 {
		t.Errorf("confirm calls = %d, want 4", f.calls)
	}

	if got, want := p.Approved(), []string{"bash", "read_file", "write_file"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Approved = %v, want %v", got, want)
	}
}

func TestAskOnceConcurrentCallsAreSafe(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	p := NewAskOnce(func(string, string) bool {
		mu.Lock()
		calls++
		mu.Unlock()
		return true
	})

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p.Check(req("bash"))
		}()
	}
	wg.Wait()
	if !p.Check(req("bash")) {
		t.Error("bash should stay approved")
	}
}

func TestSwitchDelegatesAndSwaps(t *testing.T) {
	sw := NewSwitch(AlwaysAllow{})
	if !sw.Check(req("bash")) || sw.Name() != "allow" {
		t.Fatalf("initial policy not active: name=%q", sw.Name())
	}

	var asked atomic.Int64
	sw.Set(AlwaysAsk{Confirm: func(string, string) bool {
		asked.Add(1)
		return false
	}})
	if sw.Check(req("bash")) {
		t.Error("AlwaysAsk denial not honored through Switch")
	}
	if asked.Load() != 1 || sw.Name() != "ask" {
		t.Errorf("after swap: asked=%d name=%q", asked.Load(), sw.Name())
	}

	if sw.Current() == nil {
		t.Error("Current returned nil")
	}

	// Hammer Set/Check under -race.
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			sw.Set(AlwaysAllow{})
		}()
		go func() {
			defer wg.Done()
			sw.Check(req("bash"))
			_ = sw.Name()
		}()
	}
	wg.Wait()
}
