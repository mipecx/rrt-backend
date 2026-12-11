package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mipecx/rrt_system/backend/internal/domain/incidents/model"
	incidentRepo "github.com/mipecx/rrt_system/backend/internal/domain/incidents/repository"
	rrtModel "github.com/mipecx/rrt_system/backend/internal/domain/rrt/model"
	rrtRepo "github.com/mipecx/rrt_system/backend/internal/domain/rrt/repository"
)

// IDs from scripts/seed.sql.
var (
	dispatcherSomchai = uuid.MustParse("44444444-1111-1111-1111-111111111111")
	touristElena      = uuid.MustParse("11111111-1111-1111-1111-222222222222")
	crewAlpha         = uuid.MustParse("55555555-1111-1111-1111-111111111111") // ready
	crewCharlie       = uuid.MustParse("55555555-1111-1111-1111-333333333333") // offline
	incidentLiam      = uuid.MustParse("99999999-9999-9999-9999-111111111111") // created, unassigned
)

// setupDB recreates the schema from migrations/ and loads scripts/seed.sql.
// It needs a PostGIS database in RRT_TEST_DATABASE_URL and is skipped without one.
func setupDB(t *testing.T) (*pgxpool.Pool, *IncidentService) {
	t.Helper()
	dsn := os.Getenv("RRT_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("RRT_TEST_DATABASE_URL is not set; skipping PostGIS integration test")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	root := filepath.Join("..", "..", "..", "..")
	files, err := filepath.Glob(filepath.Join(root, "migrations", "*.up.sql"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no migrations found: %v", err)
	}
	sort.Strings(files)
	files = append(files, filepath.Join(root, "scripts", "seed.sql"))

	if _, err := pool.Exec(ctx, "DROP SCHEMA public CASCADE; CREATE SCHEMA public;"); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		sql, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("%s: %v", filepath.Base(f), err)
		}
	}

	svc := NewService(incidentRepo.NewRepository(pool, nil), rrtRepo.NewRepository(pool), pool).(*IncidentService)
	return pool, svc
}

func crewStatus(t *testing.T, pool *pgxpool.Pool, id uuid.UUID) rrtModel.RrtStatus {
	t.Helper()
	var s rrtModel.RrtStatus
	if err := pool.QueryRow(context.Background(), "SELECT status FROM rrt WHERE id = $1", id).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

type incidentRow struct {
	status   model.IncidentStatus
	rrtID    *uuid.UUID
	closedAt *time.Time
}

func incidentState(t *testing.T, pool *pgxpool.Pool, id uuid.UUID) incidentRow {
	t.Helper()
	var r incidentRow
	err := pool.QueryRow(context.Background(), "SELECT status, rrt_id, closed_at FROM incidents WHERE id = $1", id).
		Scan(&r.status, &r.rrtID, &r.closedAt)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func setCrewStatus(t *testing.T, pool *pgxpool.Pool, id uuid.UUID, s rrtModel.RrtStatus) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), "UPDATE rrt SET status = $1 WHERE id = $2", s, id); err != nil {
		t.Fatal(err)
	}
}

func newIncident(t *testing.T, svc *IncidentService) uuid.UUID {
	t.Helper()
	inc, err := svc.CreateIncident(context.Background(), model.CreateIncidentRequest{
		TouristID: touristElena, Battery: 50, Lat: 12.9262, Lng: 100.8745, Description: "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	return inc.ID
}

func TestIncidentLifecycle(t *testing.T) {
	pool, svc := setupDB(t)
	ctx := context.Background()

	if err := svc.AssignRRT(ctx, crewAlpha, incidentLiam, dispatcherSomchai); err != nil {
		t.Fatalf("AssignRRT() error = %v", err)
	}
	inc := incidentState(t, pool, incidentLiam)
	if inc.status != model.StatusInProgress || inc.rrtID == nil || *inc.rrtID != crewAlpha {
		t.Fatalf("after assign: incident = %+v, want in_progress with crew Alpha", inc)
	}
	if s := crewStatus(t, pool, crewAlpha); s != rrtModel.StatusEnRoute {
		t.Fatalf("after assign: crew status = %s, want en_route", s)
	}

	if err := svc.ArriveRRT(ctx, incidentLiam); err != nil {
		t.Fatalf("ArriveRRT() error = %v", err)
	}
	if inc := incidentState(t, pool, incidentLiam); inc.status != model.StatusArrived {
		t.Fatalf("after arrive: incident status = %s, want arrived", inc.status)
	}
	if s := crewStatus(t, pool, crewAlpha); s != rrtModel.StatusArrived {
		t.Fatalf("after arrive: crew status = %s, want arrived", s)
	}

	if err := svc.ResolveIncident(ctx, incidentLiam); err != nil {
		t.Fatalf("ResolveIncident() error = %v", err)
	}
	inc = incidentState(t, pool, incidentLiam)
	if inc.status != model.StatusResolved || inc.closedAt == nil {
		t.Fatalf("after resolve: incident = %+v, want resolved with closed_at", inc)
	}
	if s := crewStatus(t, pool, crewAlpha); s != rrtModel.StatusIdle {
		t.Fatalf("after resolve: crew status = %s, want ready", s)
	}

	active, err := svc.GetActiveIncidents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range active {
		if a.ID == incidentLiam {
			t.Error("resolved incident is still listed as active")
		}
	}
}

func TestAssignRRT_CrewNotReady(t *testing.T) {
	pool, svc := setupDB(t)

	err := svc.AssignRRT(context.Background(), crewCharlie, incidentLiam, dispatcherSomchai)
	if !errors.Is(err, rrtRepo.ErrStatusConflict) {
		t.Fatalf("assigning an offline crew: err = %v, want ErrStatusConflict", err)
	}
	if inc := incidentState(t, pool, incidentLiam); inc.status != model.StatusCreated || inc.rrtID != nil {
		t.Errorf("incident changed after a failed assignment: %+v", inc)
	}
}

func TestAssignRRT_AlreadyAssignedRollsBackCrew(t *testing.T) {
	pool, svc := setupDB(t)
	ctx := context.Background()
	setCrewStatus(t, pool, crewCharlie, rrtModel.StatusIdle)

	if err := svc.AssignRRT(ctx, crewAlpha, incidentLiam, dispatcherSomchai); err != nil {
		t.Fatal(err)
	}
	err := svc.AssignRRT(ctx, crewCharlie, incidentLiam, dispatcherSomchai)
	if !errors.Is(err, incidentRepo.ErrAlreadyAssigned) {
		t.Fatalf("second assignment: err = %v, want ErrAlreadyAssigned", err)
	}
	// The crew update and the incident update share one transaction:
	// Charlie must not be left en_route for a call he did not get.
	if s := crewStatus(t, pool, crewCharlie); s != rrtModel.StatusIdle {
		t.Errorf("crew Charlie status = %s after the rolled-back assignment, want ready", s)
	}
	if inc := incidentState(t, pool, incidentLiam); *inc.rrtID != crewAlpha {
		t.Errorf("incident crew = %s, want Alpha", inc.rrtID)
	}
}

func TestAssignRRT_ConcurrentDispatchers(t *testing.T) {
	pool, svc := setupDB(t)
	ctx := context.Background()
	setCrewStatus(t, pool, crewCharlie, rrtModel.StatusIdle)
	incident := newIncident(t, svc)

	// Two dispatchers send different crews to the same call at the same moment.
	crews := []uuid.UUID{crewAlpha, crewCharlie}
	errs := make([]error, len(crews))
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i, crew := range crews {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs[i] = svc.AssignRRT(ctx, crew, incident, dispatcherSomchai)
		}()
	}
	close(start)
	wg.Wait()

	winners := 0
	for i, err := range errs {
		status := crewStatus(t, pool, crews[i])
		switch {
		case err == nil:
			winners++
			if status != rrtModel.StatusEnRoute {
				t.Errorf("winning crew status = %s, want en_route", status)
			}
		case errors.Is(err, incidentRepo.ErrAlreadyAssigned):
			if status != rrtModel.StatusIdle {
				t.Errorf("losing crew status = %s, want ready", status)
			}
		default:
			t.Errorf("unexpected error: %v", err)
		}
	}
	if winners != 1 {
		t.Fatalf("%d assignments succeeded, want exactly 1", winners)
	}
}

func TestArriveRRT_WithoutCrew(t *testing.T) {
	_, svc := setupDB(t)
	if err := svc.ArriveRRT(context.Background(), incidentLiam); err == nil {
		t.Fatal("ArriveRRT() on an unassigned incident succeeded")
	}
}
