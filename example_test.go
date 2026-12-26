package cron_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"time"

	"google.golang.org/protobuf/proto"

	"braid.services/cron"
	cronv1 "braid.services/cron/proto/braid/cron/v1"
	"braid.services/proc"
)

// A program on one node keeps its cron process's State in a file, and starts
// from it. The first time there is none, and it does not wait for the night.
func Example_stateInAFile() {
	dir, err := os.MkdirTemp("", "cron")
	if err != nil {
		log.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	for range 2 { // the program, and the program started again
		if err := program(filepath.Join(dir, "cron.state")); err != nil {
			log.Fatal(err)
		}
	}
	// Output:
	// never ran: running it now
	// synced
	// ran before: what the schedule missed since is caught up
}

func program(path string) error {
	last, err := load(path)
	if err != nil {
		return err
	}
	node, err := proc.NewNode(proc.Config{Name: "a"})
	if err != nil {
		return err
	}

	// OnState must not block: it leaves the latest State to a goroutine that
	// writes it.
	states, written := make(chan *cronv1.State, 1), make(chan struct{})
	go func() {
		defer close(written)
		for s := range states {
			if err := save(path, s); err != nil {
				log.Print(err)
			}
		}
	}()
	defer func() {
		_ = node.Stop(context.Background()) // the cron process ends, and OnState with it
		close(states)
		<-written
	}()

	synced := make(chan struct{}, 1)
	c, err := cron.Start(node, cron.Spec{
		Jobs: []cron.Job{{
			Name: "sync", Spec: "0 3 * * *", StartingDeadline: 12 * time.Hour, Overlap: cron.Forbid,
			Action: cron.Func(func(context.Context, cron.Run) error { synced <- struct{}{}; return nil }),
		}},
		Resume: last,
		OnState: func(s *cronv1.State) {
			select {
			case <-states: // one not written yet, that s takes the place of
			default:
			}
			states <- s
		},
	})
	if err != nil {
		return err
	}
	if _, ran := last.GetLastRun()["sync"]; ran {
		fmt.Println("ran before: what the schedule missed since is caught up")
		return nil
	}
	fmt.Println("never ran: running it now")
	if err := c.RunJob(context.Background(), node, "sync"); err != nil {
		return err
	}
	<-synced
	fmt.Println("synced")
	return nil
}

// load returns the State kept at path, nil if there is none yet.
func load(path string) (*cronv1.State, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	s := &cronv1.State{}
	return s, proto.Unmarshal(b, s)
}

// save keeps s at path: whole, or not at all.
func save(path string, s *cronv1.State) error {
	b, err := proto.Marshal(s)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path+".new", b, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

func ExampleSchedule_Next() {
	s, err := cron.Parse("30 1 * * *")
	if err != nil {
		panic(err)
	}
	// On November 1, 2026, New York's clocks go back from 02:00 to 01:00:
	// 01:30 comes twice, and the job runs the first time.
	ny, _ := time.LoadLocation("America/New_York")
	t := time.Date(2026, 10, 31, 12, 0, 0, 0, ny)
	for range 3 {
		t = s.Next(t)
		fmt.Println(t.Format("Mon Jan 2 15:04 MST"))
	}
	// Output:
	// Sun Nov 1 01:30 EDT
	// Mon Nov 2 01:30 EST
	// Tue Nov 3 01:30 EST
}
