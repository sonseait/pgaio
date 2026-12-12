package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"pgaio/model"
)

// WalG wraps wal-g CLI operations.
type WalG struct {
	dataDir string
	jobs    *JobStore
	config  *ConfigStore

	// opMu serializes destructive cluster operations (backup/restore) so that
	// two restores — or a restore racing a backup — can never run at once.
	opMu sync.Mutex
	// Keep startup options across a failed recovery so it can be retried via
	// the still-running API even when PostgreSQL is no longer accepting SQL.
	pgOptions string
	pgLogPath string
}

// setPgEnv sets PostgreSQL connection env vars on a command.
func setPgEnv(cmd *exec.Cmd) {
	cmd.Env = append(os.Environ(),
		"PGUSER="+getEnvOrDefault("POSTGRESQL_USERNAME", "postgres"),
		"PGPASSWORD="+getEnvOrDefault("POSTGRESQL_PASSWORD", ""),
		"PGDATABASE="+getEnvOrDefault("POSTGRESQL_DATABASE", "postgres"),
		"PGHOST="+getEnvOrDefault("PGHOST", "/tmp"),
	)
}

// setWalGDeltaLimit prevents WAL-G from promoting scheduled deltas to full
// backups before the separately configured full-backup schedule runs.
func setWalGDeltaLimit(cmd *exec.Cmd) {
	cmd.Env = append(cmd.Env, "WALG_DELTA_MAX_STEPS=1000")
}

func getEnvOrDefault(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func NewWalG(dataDir string, jobs *JobStore, config *ConfigStore) *WalG {
	if dataDir == "" {
		dataDir = "/bitnami/postgresql/data"
	}
	return &WalG{dataDir: dataDir, jobs: jobs, config: config}
}

// RawBackup is the struct wal-g backup-list --json outputs.
type RawBackup struct {
	BackupName       string      `json:"backup_name"`
	Time             string      `json:"time"`
	FinishTime       string      `json:"finish_time"`
	DateFmt          string      `json:"date_fmt"`
	WalFileName      string      `json:"wal_file_name"`
	StartLSN         json.Number `json:"start_lsn"`
	FinishLSN        json.Number `json:"finish_lsn"`
	Hostname         string      `json:"hostname"`
	DataDir          string      `json:"data_dir"`
	PgVersion        int         `json:"pg_version"`
	IsPermanent      bool        `json:"is_permanent"`
	SystemIdentifier json.Number `json:"system_identifier,omitempty"`
	CompressedSize   int64       `json:"compressed_size"`
	UncompressedSize int64       `json:"uncompressed_size"`
}

// BackupSize reads only the named backup's stored metadata.
func (w *WalG) BackupSize(ctx context.Context, name string) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "wal-g", "st", "cat", "basebackups_005/"+name+"/metadata.json")
	setPgEnv(cmd)
	out, err := cmd.Output()
	if err != nil {
		return 0, err
	}
	var metadata struct {
		CompressedSize *int64 `json:"compressed_size"`
	}
	if err := json.Unmarshal(out, &metadata); err != nil {
		return 0, fmt.Errorf("parse backup metadata: %w", err)
	}
	if metadata.CompressedSize == nil || *metadata.CompressedSize < 0 {
		return 0, errors.New("missing or invalid compressed size")
	}
	return *metadata.CompressedSize, nil
}

// ListBackups returns the list of wal-g backups.
func (w *WalG) ListBackups(ctx context.Context, detail bool) (*model.BackupListResponse, error) {
	args := []string{"backup-list", "--json"}
	if detail {
		args = append(args, "--detail")
	}
	cmd := exec.CommandContext(ctx, "wal-g", args...)
	setPgEnv(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("wal-g backup-list failed: %s: %w", stderr.String(), err)
	}

	output := strings.TrimSpace(stdout.String())
	var raw []RawBackup
	if output != "" {
		if err := json.Unmarshal([]byte(output), &raw); err != nil {
			return nil, fmt.Errorf("failed to parse backup list: %w", err)
		}
	}

	backups := make([]model.Backup, 0, len(raw))
	var totalSize int64
	for _, r := range raw {
		startTime, _ := parseWalgTime(r.Time)
		if !detail {
			backups = append(backups, model.Backup{Name: r.BackupName, ModifiedTime: startTime, WalFileName: r.WalFileName})
			continue
		}
		finishTime, _ := parseWalgTime(r.FinishTime)

		backups = append(backups, model.Backup{
			Name:             r.BackupName,
			StartTime:        startTime,
			FinishTime:       finishTime,
			StartLSN:         r.StartLSN.String(),
			FinishLSN:        r.FinishLSN.String(),
			Hostname:         r.Hostname,
			DataDir:          r.DataDir,
			CompressedSize:   r.CompressedSize,
			UncompressedSize: r.UncompressedSize,
			IsPermanent:      r.IsPermanent,
			WalFileName:      r.WalFileName,
		})
		totalSize += r.CompressedSize
	}

	resp := &model.BackupListResponse{
		Backups:     backups,
		BackupCount: len(backups),
	}
	if detail {
		resp.TotalSize = humanBytes(totalSize)
	}
	resp.LastBackup = latestByTime(backups)
	return resp, nil
}

// latestByTime returns the name of the most recent backup by finish time
// (falling back to start or object modification time).
func latestByTime(backups []model.Backup) string {
	var (
		latestName string
		latestTime time.Time
	)
	for _, b := range backups {
		candidate := b.FinishTime
		if candidate.IsZero() {
			candidate = b.StartTime
		}
		if candidate.IsZero() {
			candidate = b.ModifiedTime
		}
		if latestName == "" || candidate.After(latestTime) {
			latestName = b.Name
			latestTime = candidate
		}
	}
	return latestName
}

func (w *WalG) LatestBackupTime(ctx context.Context) (time.Time, error) {
	resp, err := w.ListBackups(ctx, true)
	if err != nil {
		return time.Time{}, err
	}
	var latest time.Time
	for _, backup := range resp.Backups {
		candidate := backup.FinishTime
		if candidate.IsZero() {
			candidate = backup.StartTime
		}
		if candidate.After(latest) {
			latest = candidate
		}
	}
	return latest, nil
}

func (w *WalG) latestBackupName(ctx context.Context) (string, error) {
	resp, err := w.ListBackups(ctx, true)
	if err != nil {
		return "", err
	}
	if len(resp.Backups) == 0 {
		return "", fmt.Errorf("no backups found")
	}
	return latestByTime(resp.Backups), nil
}

func parseWalgTime(s string) (time.Time, error) {
	formats := []string{
		time.RFC3339,
		"2006-01-02T15:04:05Z",
		"2006-01-02T15:04:05.000Z",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05.999999+00:00",
	}
	for _, f := range formats {
		if t, err := time.Parse(f, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("unable to parse time: %s", s)
}

// TriggerBackup starts a manual incremental backup.
func (w *WalG) TriggerBackup(ctx context.Context) (*model.BackupTriggerResponse, error) {
	return w.triggerBackup(ctx, "incremental")
}

// TriggerFullBackup starts a full backup, independent of the existing chain.
func (w *WalG) TriggerFullBackup(ctx context.Context) (*model.BackupTriggerResponse, error) {
	return w.triggerBackup(ctx, "full")
}

// TriggerIncrementalBackup starts a delta backup based on the newest backup.
// It is skipped until a scheduled or manually requested full backup exists.
func (w *WalG) TriggerIncrementalBackup(ctx context.Context) (*model.BackupTriggerResponse, error) {
	return w.triggerBackup(ctx, "incremental")
}

func (w *WalG) triggerBackup(_ context.Context, kind string) (*model.BackupTriggerResponse, error) {
	job := w.jobs.Start("backup", "wal-g backup-push", "", kind+" backup queued", map[string]string{"kind": kind})
	go func() {
		// Serialize against restores and other backups — concurrent
		// backup-push / restore would corrupt the cluster or the WAL stream.
		w.opMu.Lock()
		defer w.opMu.Unlock()

		args := []string{"backup-push", w.dataDir}
		actualKind := kind
		if kind == "full" {
			args = append(args, "--full")
		} else {
			backups, err := w.ListBackups(context.Background(), true)
			if err != nil {
				w.jobs.Fail(job.ID, "incremental backup could not inspect base backup", err.Error())
				return
			}
			if len(backups.Backups) == 0 {
				w.jobs.Cancel(job.ID, "incremental backup skipped: no full base backup yet")
				return
			}
			args = append(args, "--delta-from-name", latestByTime(backups.Backups))
		}
		w.jobs.Update(job.ID, "running WAL-G "+actualKind+" backup", "")
		log.Printf("[walg] starting %s backup...", actualKind)
		cmd := exec.Command("wal-g", args...)
		setPgEnv(cmd)
		if actualKind == "incremental" {
			setWalGDeltaLimit(cmd)
		}
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			w.jobs.Fail(job.ID, "backup failed", stderr.String())
			log.Printf("[walg] %s backup failed: %s: %v", actualKind, stderr.String(), err)
			return
		}
		log.Printf("[walg] %s backup completed successfully", actualKind)

		// Enforce retention so S3 storage does not grow unbounded.
		if msg := w.applyRetention(); msg != "" {
			w.jobs.Complete(job.ID, actualKind+" backup completed successfully; "+msg)
			return
		}
		w.jobs.Complete(job.ID, actualKind+" backup completed successfully")
	}()

	return &model.BackupTriggerResponse{
		Message: kind + " backup triggered in background",
		Status:  "running",
		JobID:   job.ID,
	}, nil
}

// applyRetention deletes old backups beyond the configured RetainCount using
// `wal-g delete retain FULL <n> --confirm`. It returns a short human-readable
// status suffix (empty when retention is disabled or nothing needed pruning).
// Retention failures are logged but never fail the backup job itself — the
// backup already succeeded, and a failed prune should not mask that.
func (w *WalG) applyRetention() string {
	if w.config == nil {
		return ""
	}
	retain := w.config.GetBackup().RetainCount
	if retain <= 0 {
		log.Println("[walg] retention disabled (retainCount <= 0), skipping prune")
		return ""
	}

	log.Printf("[walg] pruning backups, retaining last %d full backups...", retain)
	cmd := exec.Command("wal-g", "delete", "retain", "FULL", strconv.Itoa(retain), "--confirm")
	setPgEnv(cmd)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		log.Printf("[walg] retention prune failed: %s: %v", stderr.String(), err)
		return "retention prune failed (see logs)"
	}
	log.Printf("[walg] retention prune complete (kept %d full backups)", retain)
	return fmt.Sprintf("pruned to last %d backups", retain)
}

func (w *WalG) VerifyBackup(ctx context.Context, backupName string) (*model.BackupTriggerResponse, error) {
	name := strings.TrimSpace(backupName)
	if name == "" || strings.EqualFold(name, "LATEST") {
		var err error
		name, err = w.latestBackupName(ctx)
		if err != nil {
			return nil, err
		}
	}

	verifyCtx, cancel := context.WithCancel(context.Background())
	job := w.jobs.start("backup_verify", name, "", "verification queued", map[string]string{
		"backupName": name,
	}, cancel)
	go func() {
		defer cancel()
		artifact, err := w.verifyBackup(verifyCtx, job.ID, name)
		if err != nil {
			w.jobs.Fail(job.ID, "verification failed", err.Error())
			return
		}
		w.jobs.CompleteWithArtifact(job.ID, "backup verification completed", artifact)
	}()

	return &model.BackupTriggerResponse{
		Message: "Backup verification started in background",
		Status:  "running",
		JobID:   job.ID,
	}, nil
}

func (w *WalG) verifyBackup(ctx context.Context, jobID, name string) (*JobArtifact, error) {
	// Remove fetched data before the caller publishes a terminal status.
	tmpDir, err := os.MkdirTemp("", "pgaio-verify-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	restoreDir := filepath.Join(tmpDir, "restore")
	if err := os.Mkdir(restoreDir, 0700); err != nil {
		return nil, err
	}
	w.jobs.Update(jobID, "fetching backup into scratch directory", "")
	fetch := exec.CommandContext(ctx, "wal-g", "backup-fetch", restoreDir, name)
	setPgEnv(fetch)
	if out, err := fetch.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("fetch backup: %w: %s", err, out)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	pgVersion, err := os.ReadFile(filepath.Join(restoreDir, "PG_VERSION"))
	if err != nil {
		return nil, fmt.Errorf("read PG_VERSION: %w", err)
	}
	controlInfo, err := os.Stat(filepath.Join(restoreDir, "global", "pg_control"))
	if err != nil {
		return nil, fmt.Errorf("stat global/pg_control: %w", err)
	}
	baseEntries, err := os.ReadDir(filepath.Join(restoreDir, "base"))
	if err != nil {
		return nil, fmt.Errorf("read base directory: %w", err)
	}

	report, err := os.CreateTemp("", fmt.Sprintf("pgaio-verify-%s-*.txt", sanitizeArtifactName(name)))
	if err != nil {
		return nil, err
	}
	n, writeErr := fmt.Fprintf(report, "PGAIO backup verification report\n================================\nbackup: %s\nverified_at: %s\npg_version: %s\nbase_directories: %d\npg_control_size_bytes: %d\n",
		name, time.Now().Format(time.RFC3339), strings.TrimSpace(string(pgVersion)), len(baseEntries), controlInfo.Size())
	if err := errors.Join(writeErr, report.Close()); err != nil {
		_ = os.Remove(report.Name())
		return nil, err
	}
	return &JobArtifact{
		Path:        report.Name(),
		Name:        filepath.Base(report.Name()),
		ContentType: "text/plain; charset=utf-8",
		SizeBytes:   int64(n),
	}, nil
}

func humanBytes(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(b)/float64(div), "KMGTPE"[exp])
}

func sanitizeArtifactName(name string) string {
	replacer := strings.NewReplacer("/", "_", "\\", "_", " ", "_", ":", "_")
	return replacer.Replace(name)
}
