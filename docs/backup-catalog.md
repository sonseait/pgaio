# Backup catalog and restore

The Backups page first loads backup names, WAL filenames, and storage modification times (`modified_time`) with `GET /api/backups?summary=1`. It then loads sizes for visible rows in the background with `GET /api/backups/{name}/size`, which reads only that backup's metadata and returns `compressed_size` in bytes. This is the size of the individual backup, not the combined size of its restore chain. Clients that need the entire detailed catalog can still use `GET /api/backups`.

Restore by exact backup name without a recovery timestamp uses the same lightweight catalog to check that the backup exists. `LATEST` and point-in-time recovery still read the detailed catalog to select by backup times. Do not delete backup objects to speed up listing: incremental backups can depend on older backups.

New deployments start with scheduled backups disabled. Enable the schedule under **Backups → backup schedule & retention** after configuring storage. Saved settings, manual backup triggers, and PostgreSQL WAL archiving are unchanged.

Cancel a running verification from **Backups** or the **Job Center**, or send an authenticated `POST /api/jobs/{id}/cancel`. The API returns `202` when cancellation is accepted, `404` for an unknown job, and `409` for a job that cannot be canceled. Poll `GET /api/jobs/{id}` for `canceled` after the download stops and temporary data is removed. Restore and backup creation are not cancelable through this endpoint.

The Job Center and job summaries show the first three log lines. Select **show more** to read the full log in a scrollable dialog.
