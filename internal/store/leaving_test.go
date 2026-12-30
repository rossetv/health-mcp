package store

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/rossetv/health-mcp/internal/model"
	"modernc.org/sqlite"
)

// An import's working tables belong to the one connection, so a request that costs
// it that connection by leaving costs the import its tables.
func TestARequestThatLeavesDuringAnImportDoesNotFailIt(t *testing.T) {
	h := newPhone(t)
	h.says("weight")
	r := h.run(proof)
	run := func(statement string) error {
		return h.s.write(context.Background(), func(tx *sql.Tx) error {
			return exec(context.Background(), tx, statement)
		})
	}
	// Reading it never ends, so a request that does is still at it when its time is up.
	h.ok(run(`CREATE TEMP VIEW endless AS
		WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n) SELECT i FROM n`))
	// Each puts something endless in the way of one request's statement.
	requests := []struct {
		name, slow, undo string
		ask              func(context.Context) error
	}{
		{
			"a sync's readings",
			`CREATE TEMP TRIGGER slow BEFORE INSERT ON samples BEGIN SELECT count(*) FROM endless; END`,
			`DROP TRIGGER slow`,
			func(ctx context.Context) error {
				return h.s.Apply(ctx, r.ID, "weight", []model.Sample{at(h.ago(time.Hour), 80)})
			},
		},
		{
			"a read",
			`CREATE TEMP VIEW samples AS SELECT i AS id, iif(i > 0, '', 'x') AS kind, i AS start, i AS "end",
				0 AS value, '' AS text, '' AS source FROM endless`,
			`DROP VIEW temp.samples`,
			func(ctx context.Context) error {
				_, err := h.s.Samples(ctx, "heart_rate", time.Unix(0, 0), h.now, -1)
				return err
			},
		},
		{
			"the last sync's time",
			`CREATE TEMP VIEW runs AS SELECT i AS seq, 0 AS started, i * 0 AS ended FROM endless`,
			`DROP VIEW temp.runs`,
			func(ctx context.Context) error {
				_, _, err := h.s.LastRun(ctx)
				return err
			},
		},
	}
	// Each comes while the import is reading the export, with its tables attached.
	leaving := func(add func(model.Sample) error) error {
		if err := add(sample("weight", start.Add(-day), 70)); err != nil {
			return err
		}
		for _, q := range requests {
			h.ok(run(q.slow))
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			if err := q.ask(ctx); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("%s: %v", q.name, err)
			}
			cancel()
			// Fails only where the connection is gone, which the import then tells.
			_ = run(q.undo)
		}
		return add(sample("weight", start.Add(-2*day), 71))
	}
	_, err := h.s.Import(context.Background(), start, leaving, nil)
	h.ok(err)
	h.holds([]float64{71, 70})
}

// A COMMIT that is interrupted as it finishes leaves the mark on the connection.
func TestARequestThatLeavesDuringACommitDoesNotCostTheConnection(t *testing.T) {
	h := newPhone(t)
	ctx, leave := context.WithCancel(context.Background())
	atCommit := func(hook sqlite.CommitHookFn) {
		conn, err := h.s.db.Conn(context.Background())
		h.ok(err)
		h.ok(conn.Raw(func(c any) error {
			c.(sqlite.HookRegisterer).RegisterCommitHook(hook)
			return nil
		}))
		h.ok(conn.Close())
	}
	// Gone with the connection, as what an import attaches is.
	h.ok(h.s.write(context.Background(), func(tx *sql.Tx) error {
		return exec(context.Background(), tx, `CREATE TEMP TABLE held (n)`)
	}))
	atCommit(func() int32 {
		leave()
		// Time for the driver to notice, while the COMMIT is still running.
		time.Sleep(20 * time.Millisecond)
		return 0
	})
	h.ok(h.s.write(ctx, func(tx *sql.Tx) error {
		return exec(ctx, tx, `INSERT INTO phones (name) VALUES ('phone')`)
	}))
	atCommit(nil)
	h.ok(h.s.write(context.Background(), func(tx *sql.Tx) error {
		return exec(context.Background(), tx, `INSERT INTO held VALUES (1)`)
	}))
}

func TestNothingIsCommittedForACallerWhoHasLeft(t *testing.T) {
	h := newPhone(t)
	ctx, leave := context.WithCancel(context.Background())
	err := h.s.write(ctx, func(tx *sql.Tx) error {
		err := exec(ctx, tx, `INSERT INTO phones (name) VALUES ('gone')`)
		leave()
		return err
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("left before the commit: %v", err)
	}
	var held int
	h.ok(h.s.write(context.Background(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(context.Background(), `SELECT count(*) FROM phones`).Scan(&held)
	}))
	if held != 0 {
		t.Errorf("%d rows were committed", held)
	}
}

// The health check gives the database a few seconds to answer.
func TestAWaitForTheDatabaseEndsWithTheRequest(t *testing.T) {
	h := newPhone(t)
	h.ok(h.s.write(context.Background(), func(*sql.Tx) error {
		ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
		defer cancel()
		answered := make(chan error, 1)
		go func() {
			_, _, err := h.s.LastRun(ctx)
			answered <- err
		}()
		select {
		case err := <-answered:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("LastRun: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("still waiting long after its time was up")
		}
		return nil
	}))
}
