package cron_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"braid.services/actor"
	"braid.services/cron"
	cronv1 "braid.services/cron/proto/braid/cron/v1"
	"braid.services/leader"
	"braid.services/proc"
	"braid.services/proc/proctest"
)

// inBubble runs f in a synctest bubble whose clock reads start.
func inBubble(t *testing.T, start string, f func(t *testing.T)) {
	t.Helper()
	when, err := time.Parse(time.RFC3339, start)
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(time.Until(when))
		f(t)
	})
}

// A reply to a caller on another node waits for the dial to it; the cron
// process does not, and starts each minute's runs on time meanwhile.
// Guards I10.
func TestReplyDoesNotHoldTheMinute(t *testing.T) {
	inBubble(t, "2026-09-28T10:07:30Z", func(t *testing.T) {
		gate := make(chan struct{})
		c := proctest.NewWith(t, []proctest.Option{proctest.WithConfig(func(name string, cfg *proc.Config) {
			if name != "a" {
				return
			}
			r := cfg.Resolver
			cfg.DialTimeout = time.Hour
			cfg.Resolver = proc.ResolverFunc(func(ctx context.Context, node string) (string, error) {
				select {
				case <-gate:
				case <-ctx.Done():
					return "", ctx.Err()
				}
				return r.Resolve(ctx, node)
			})
		})}, "a", "b")
		r := &runs{}
		if _, err := cron.Start(c.Node("a"), cron.Spec{Jobs: []cron.Job{
			{Name: "every", Spec: "* * * * *", Action: r.action()},
			{Name: "daily", Spec: "@daily", Action: r.action()},
		}}, proc.WithName("cron")); err != nil {
			t.Fatal(err)
		}
		disabled := make(chan error, 1)
		go func() { disabled <- cron.Named("a", "cron").DisableJob(context.Background(), c.Node("b"), "daily") }()
		sleepUntil(t, "2026-09-28T10:09:30Z")
		check(t, "runs while the reply waits", r.String(), "every 10:08 UTC; every 10:09 UTC")
		select {
		case err := <-disabled:
			t.Fatalf("answered with no link back: %v", err)
		default:
		}
		close(gate)
		if err := <-disabled; err != nil {
			t.Fatal(err)
		}
	})
}

// A run calls a process of another node; that node disables the job.
func TestAcrossNodes(t *testing.T) {
	inBubble(t, "2026-09-28T10:07:30Z", func(t *testing.T) {
		c := proctest.New(t, "a", "b")
		got := make(chan string, 4)
		if _, err := c.Node("b").Spawn(func(p *proc.Process[*wrapperspb.StringValue]) error {
			for {
				m, err := p.Receive()
				if err != nil {
					return err
				}
				got <- m.Body.GetValue()
				_ = m.Reply(&emptypb.Empty{}, nil)
			}
		}, proc.WithName("echo")); err != nil {
			t.Fatal(err)
		}
		echo := proc.Named[*wrapperspb.StringValue]("b", "echo")
		f := &failures{}
		crontab, err := cron.Start(c.Node("a"), cron.Spec{Jobs: []cron.Job{{
			Name: "call", Spec: "* * * * *", OnFailure: f.on,
			Action: cron.Call(echo, func(r cron.Run) *wrapperspb.StringValue {
				return wrapperspb.String("called " + r.Time.Format("15:04"))
			}),
		}}}, proc.WithName("cron"))
		if err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T10:08:30Z")
		if err := cron.Named("a", "cron").DisableJob(t.Context(), c.Node("b"), "call"); err != nil {
			t.Fatal(err)
		}
		sleepUntil(t, "2026-09-28T10:10:30Z")
		close(got)
		var received []string
		for s := range got {
			received = append(received, s)
		}
		check(t, "received on b", strings.Join(received, "; "), "called 10:08")
		check(t, "failures", f.String(), "")
		check(t, "call", inspect(t, c.Node("a"), crontab.Addr().PID())["call"], "* * * * * UTC, disabled, last 2026-09-28T10:08:00Z")
	})
}

// nodeRuns records each run with the node it ran on.
type nodeRuns struct {
	mu   sync.Mutex
	seen map[string][]string // by job: "15:04 node"
}

func (r *nodeRuns) action(p *proc.Process[proto.Message], run cron.Run) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen[run.Job] = append(r.seen[run.Job], run.Time.Format("15:04")+" "+p.Node().ID().Name)
	return nil
}

func (r *nodeRuns) of(job string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.seen[job], "; ")
}

// A cron process run as a leader's singleton runs its jobs on the leader.
// When the leader goes, the next one resumes from the State the last one
// saved: a job with a StartingDeadline starts the run it missed meanwhile,
// once, and one without skips it; no run starts twice.
func TestLeaderSingleton(t *testing.T) {
	inBubble(t, "2026-09-28T10:09:30Z", func(t *testing.T) {
		voters := []string{"a", "b", "c"}
		c := proctest.New(t, voters...)
		cl := leader.Cluster{Name: "cron", Voters: voters}
		r := &nodeRuns{seen: map[string][]string{}}
		jobs := []cron.Job{
			{Name: "minute", Spec: "* * * * *", Action: r.action},
			{Name: "tenth", Spec: "*/10 * * * *", StartingDeadline: 10 * time.Minute, Action: r.action},
		}
		for _, v := range voters {
			if _, err := leader.Start(c.Node(v), leader.Spec[*cronv1.State]{
				Cluster:           cl,
				Store:             leader.Memory(),
				ElectionTimeout:   time.Second,
				HeartbeatInterval: 250 * time.Millisecond,
				Singleton: func(l *leader.Lease[*cronv1.State], last *cronv1.State) (actor.ChildSpec, error) {
					return cron.Child("cron", cron.Spec{Jobs: jobs, Resume: last, OnState: func(s *cronv1.State) { _ = l.Save(s) }})
				},
			}); err != nil {
				t.Fatal(err)
			}
		}
		first := leaderOf(t, c, cl, voters)
		sleepUntil(t, "2026-09-28T10:15:30Z")

		// The other two cannot elect a leader until they hear each other.
		rest := slices.DeleteFunc(slices.Clone(voters), func(v string) bool { return v == first })
		c.Partition(rest[0], rest[1])
		c.Kill(first)
		sleepUntil(t, "2026-09-28T10:22:30Z")
		c.Heal(rest[0], rest[1])
		next := leaderOf(t, c, cl, rest)
		sleepUntil(t, "2026-09-28T10:23:30Z")

		var minutes []string
		for m := 10; m <= 15; m++ {
			minutes = append(minutes, fmt.Sprintf("10:%02d %s", m, first))
		}
		minutes = append(minutes, "10:22 "+next, "10:23 "+next)
		check(t, "minute", r.of("minute"), strings.Join(minutes, "; "))
		check(t, "tenth", r.of("tenth"), "10:10 "+first+"; 10:20 "+next)
	})
}

// leaderOf waits until nodes agree on a leader among them, and returns it.
func leaderOf(t *testing.T, c *proctest.Cluster, cl leader.Cluster, nodes []string) string {
	t.Helper()
	for range 200 {
		var names []string
		for _, n := range nodes {
			i, err := cl.Status(t.Context(), c.Node(n), n)
			if err != nil {
				t.Fatal(err)
			}
			names = append(names, i.Leader)
		}
		if l := names[0]; slices.Contains(nodes, l) && !slices.ContainsFunc(names, func(n string) bool { return n != l }) {
			return l
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("%v agreed on no leader", nodes)
	return ""
}
