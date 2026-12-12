package service

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestJobStoreLifecycle(t *testing.T) {
	store := NewJobStore()

	job := store.Start("backup", "cluster", "postgres", "queued", map[string]string{"kind": "full"})
	if job.ID == "" {
		t.Fatal("expected job ID")
	}
	if job.Status != JobStatusRunning {
		t.Fatalf("expected running status, got %s", job.Status)
	}

	store.Update(job.ID, "in progress", "step 1")
	store.CompleteWithArtifact(job.ID, "done", &JobArtifact{
		Path:        "/tmp/pgaio-test",
		Name:        "backup.dump",
		ContentType: "application/octet-stream",
		SizeBytes:   42,
	})

	got := store.Get(job.ID)
	if got == nil {
		t.Fatal("expected stored job")
	}
	if got.Status != JobStatusSucceeded {
		t.Fatalf("expected succeeded status, got %s", got.Status)
	}
	if got.Artifact == nil || got.Artifact.Name != "backup.dump" {
		t.Fatalf("expected artifact metadata, got %#v", got.Artifact)
	}
	if got.Metadata["kind"] != "full" {
		t.Fatalf("expected metadata to be preserved, got %#v", got.Metadata)
	}

	list := store.List("", 10)
	if len(list) != 1 {
		t.Fatalf("expected one job, got %d", len(list))
	}
}

func TestCancelRunningBackupVerification(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	script := "#!/bin/sh\ntouch \"$2/started\"\nexec sleep 30\n"
	if err := os.WriteFile(filepath.Join(dir, "wal-g"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	jobs := NewJobStore()
	restore := jobs.Start("restore", "base", "", "", nil)
	if found, accepted := jobs.RequestCancel(restore.ID); !found || accepted {
		t.Fatal("restore must not be cancelable")
	}
	result, err := NewWalG("", jobs, nil).VerifyBackup(t.Context(), "base")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { jobs.RequestCancel(result.JobID) })
	wait := func(ready func() bool) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); !ready(); {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for verification: %+v", jobs.Get(result.JobID))
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	wait(func() bool {
		files, _ := filepath.Glob(filepath.Join(dir, "pgaio-verify-*", "restore", "started"))
		return len(files) == 1
	})
	if !jobs.Get(result.JobID).Cancelable {
		t.Fatal("running verification must be cancelable")
	}
	if found, accepted := jobs.RequestCancel(result.JobID); !found || !accepted {
		t.Fatal("verification cancellation was not accepted")
	}
	wait(func() bool { return jobs.Get(result.JobID).Status != JobStatusRunning })
	if job := jobs.Get(result.JobID); job.Status != JobStatusCanceled || job.Cancelable || job.Artifact != nil {
		t.Fatalf("unexpected job after cancellation: %+v", job)
	}
	if paths, _ := filepath.Glob(filepath.Join(dir, "pgaio-verify-*")); len(paths) != 0 {
		t.Fatalf("verification files were not removed: %v", paths)
	}
	if found, accepted := jobs.RequestCancel(result.JobID); !found || accepted {
		t.Fatal("finished verification must not be cancelable")
	}
}
