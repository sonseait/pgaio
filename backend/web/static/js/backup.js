// PGAIO — Backup Module (Schedule + Retention + Backups + PITR)

const Backup = {
  _jobId: null,
  _poller: null,
  _catalogLoad: null,

  async render(container) {
    container.innerHTML = `
            <div class="card mb-8" id="schedule-card"><span class="dim mono-xs">loading schedule...</span></div>
            <div class="mb-8" id="backup-job-status"></div>
            <div class="flex-between mb-8">
                <span class="card-title" style="margin:0">wal-g backups</span>
                <div style="display:flex;gap:6px">
                    <button class="btn btn-sm" id="btn-verify-latest" title="Fetch latest backup into scratch storage and validate its core files">
                        <i data-lucide="shield-check" class="icon-sm"></i> verify latest
                    </button>
                    <button class="btn btn-sm" id="btn-pitr" title="Point-In-Time Recovery">
                        <i data-lucide="clock" class="icon-sm"></i> pitr
                    </button>
                    <button class="btn btn-primary" id="btn-trigger-backup">
                        <i data-lucide="play" class="icon-sm"></i> trigger incremental
                    </button>
                    <button class="btn btn-sm" id="btn-trigger-full">
                        <i data-lucide="database-backup" class="icon-sm"></i> trigger full
                    </button>
                </div>
            </div>
            <div class="card" style="padding:0">
                <div class="overflow-auto" style="height:calc(100vh - 192px); max-height: none;">
                    <table class="data-table" style="table-layout:fixed;width:100%">
                        <thead><tr><th>name</th><th style="width:90px" title="Compressed size of this backup only">size</th><th style="width:90px">modified</th><th style="width:60px">method</th><th>wal</th><th style="width:117px">actions</th></tr></thead>
                        <tbody id="backup-list"><tr><td colspan="6" class="text-center dim py-16">loading...</td></tr></tbody>
                    </table>
                </div>
            </div>
        `;
    lucide.createIcons();
    document
      .getElementById("btn-trigger-backup")
      .addEventListener("click", () => this.triggerBackup());
    document
      .getElementById("btn-trigger-full")
      .addEventListener("click", () => this.triggerBackup("full"));
    document
      .getElementById("btn-verify-latest")
      .addEventListener("click", () => this.verifyBackup("LATEST"));
    document
      .getElementById("btn-pitr")
      .addEventListener("click", () => this.showPITRModal());
    document.getElementById("backup-list").addEventListener("click", (event) => {
      const button = event.target.closest("button[data-action]");
      const name = button?.closest("tr")?.dataset.backupName;
      if (!name) return;
      if (button.dataset.action === "verify") this.verifyBackup(name);
      if (button.dataset.action === "restore") this.restore(name);
    });
    await Promise.all([this.loadSchedule(), this.loadBackups()]);
    this.renderJobStatus();
  },

  // ===== Schedule + Retention (single card) =====
  async loadSchedule() {
    try {
      const [schedRes, settingsRes] = await Promise.all([
        api("/backups/schedule"),
        api("/settings"),
      ]);
      const d = schedRes.data || {};
      const cfg = settingsRes.data || {};
      const el = document.getElementById("schedule-card");
      if (!el) return;

      el.innerHTML = `
                <div class="card-title" style="margin-bottom:6px">backup schedule & retention</div>
                <div style="display:flex;align-items:center;gap:12px;flex-wrap:wrap">
                    <label class="mono-xs" style="display:flex;align-items:center;gap:4px">
                        <input type="checkbox" id="sched-enabled" ${d.enabled ? "checked" : ""}>
                        <span>${d.enabled ? '<span class="green">enabled</span>' : '<span class="dim">disabled</span>'}</span>
                    </label>
                    <span class="mono-xs dim">incremental</span>
                    <select id="sched-incremental-interval"
                        style="background:var(--bg-0);border:1px solid var(--border);color:var(--text-1);
                        padding:2px 6px;font-size:11px;font-family:var(--font)">
                        ${[1, 3, 6, 12, 24].map((h) => `<option value="${h}" ${d.incrementalIntervalHours === h ? "selected" : ""}>every ${h}h</option>`).join("")}
                    </select>
                    <span class="dim mono-xs">·</span>
                    <span class="mono-xs dim">full</span>
                    <select id="sched-full-weekday"
                        style="background:var(--bg-0);border:1px solid var(--border);color:var(--text-1);
                        padding:2px 6px;font-size:11px;font-family:var(--font)">
                        ${["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"].map((day, index) => `<option value="${index}" ${d.fullWeekday === index ? "selected" : ""}>${day}</option>`).join("")}
                    </select>
                    <select id="sched-full-hour"
                        style="background:var(--bg-0);border:1px solid var(--border);color:var(--text-1);
                        padding:2px 6px;font-size:11px;font-family:var(--font)">
                        ${Array.from({ length: 24 }, (_, hour) => `<option value="${hour}" ${d.fullHour === hour ? "selected" : ""}>${String(hour).padStart(2, "0")}:00</option>`).join("")}
                    </select>
                    <span class="dim mono-xs">·</span>
                    <span class="mono-xs dim">keep</span>
                    <select id="retain-count"
                        style="background:var(--bg-0);border:1px solid var(--border);color:var(--text-1);
                        padding:2px 6px;font-size:11px;font-family:var(--font)">
                        ${[3, 5, 7, 10, 14, 30].map((n) => `<option value="${n}" ${cfg.backup?.retainCount === n ? "selected" : ""}>${n} backups</option>`).join("")}
                    </select>
                    <button onclick="Backup.saveSchedule()" class="btn btn-sm" style="font-size:9px">save</button>
                    ${d.nextIncrementalRun ? `<span class="mono-xs dim" style="margin-left:auto">next inc: ${new Date(d.nextIncrementalRun).toLocaleString()} · full: ${new Date(d.nextFullRun).toLocaleString()}</span>` : ""}
                </div>
            `;
    } catch (e) {
      /* handled */
    }
  },

  async saveSchedule() {
    try {
      const settingsRes = await api("/settings");
      const cfg = settingsRes.data;
      cfg.backup.enabled =
        document.getElementById("sched-enabled")?.checked || false;
      cfg.backup.incrementalIntervalHours =
        parseInt(document.getElementById("sched-incremental-interval")?.value) || 1;
      cfg.backup.fullWeekday =
        parseInt(document.getElementById("sched-full-weekday")?.value) || 0;
      cfg.backup.fullHour =
        parseInt(document.getElementById("sched-full-hour")?.value) || 0;
      cfg.backup.retainCount =
        parseInt(document.getElementById("retain-count")?.value) || 7;
      await apiProtected("/settings", {
        method: "POST",
        body: JSON.stringify(cfg),
      });
      showToast("backup settings saved", "success");
      await this.loadSchedule();
    } catch (e) {
      /* handled */
    }
  },

  // ===== Backup List =====
  async loadBackups() {
    const tbody = document.getElementById("backup-list");
    if (!tbody) return;
    this.stopLoadingCatalog();
    this._catalogLoad = new AbortController();
    const { signal } = this._catalogLoad;
    try {
      const res = await api("/backups?summary=1", { signal });
      if (signal.aborted) return;
      const data = res.data || {};
      const list = data.backups || [];
      if (!list.length) {
        tbody.innerHTML =
          '<tr><td colspan="6" class="text-center dim py-16">no backups found</td></tr>';
        return;
      }
      tbody.innerHTML = list
        .sort((a, b) => (Date.parse(b.modified_time) || 0) - (Date.parse(a.modified_time) || 0))
        .map((b) => {
          const isDelta = b.backup_name && b.backup_name.includes("_D_");
          return `<tr data-backup-name="${escHtml(b.backup_name)}">
                <td>${escHtml(b.backup_name)}</td>
                <td data-backup-size aria-label="Size not loaded">-</td>
                <td>${b.modified_time ? timeAgo(b.modified_time) : "-"}</td>
                <td><span class="badge ${isDelta ? "badge-yellow" : "badge-blue"}">${isDelta ? "delta" : "full"}</span></td>
                <td class="mono-xs">${escHtml(b.wal_file_name) || "-"}</td>
                <td>
                    <div style="display:flex;gap:4px">
                        <button data-action="verify" class="btn btn-sm" title="verify backup fetch" style="font-size:9px">verify</button>
                        <button data-action="restore" class="btn btn-sm btn-danger">restore</button>
                    </div>
                </td>
            </tr>`;
        })
        .join("");
      this.loadSizes(tbody, signal);
    } catch (e) {
      if (signal.aborted) return;
      tbody.innerHTML = `<tr><td colspan="6" class="dim text-center py-16">error: ${escHtml(e.message)}</td></tr>`;
    }
  },

  stopLoadingCatalog() {
    this._catalogLoad?.abort();
    this._catalogLoad = null;
  },

  loadSizes(tbody, signal) {
    // ponytail: read visible sizes on demand; batch requests only if per-row overhead matters.
    const visible = new Set();
    let active = 0;
    const loadVisible = () => {
      for (const cell of visible) {
        if (signal.aborted || active >= 3) break;
        visible.delete(cell);
        observer.unobserve(cell);
        const name = cell.closest("tr").dataset.backupName;
        active++;
        api(`/backups/${encodeURIComponent(name)}/size`, { signal, quiet: true })
          .then(({ data }) => {
            cell.textContent = formatBytes(data.compressed_size);
            cell.removeAttribute("aria-label");
          })
          .catch(() => {
            if (signal.aborted) return;
            cell.title = "Backup size unavailable";
            cell.setAttribute("aria-label", cell.title);
          })
          .finally(() => { active--; loadVisible(); });
      }
    };
    const observer = new IntersectionObserver((entries) => {
      for (const { target, isIntersecting } of entries) {
        if (isIntersecting) visible.add(target);
        else visible.delete(target);
      }
      loadVisible();
    }, { root: tbody.closest(".overflow-auto") });
    signal.addEventListener("abort", () => observer.disconnect(), { once: true });
    for (const cell of tbody.querySelectorAll("[data-backup-size]")) observer.observe(cell);
  },

  async triggerBackup(kind = "incremental") {
    try {
      showToast(`starting ${kind} backup...`, "info");
      const res = await apiProtected("/backups/trigger", {
        method: "POST",
        body: JSON.stringify({ kind }),
      });
      this.trackJob(res.data?.jobId);
      showToast(`${kind} backup started`, "success");
    } catch (e) {
      /* handled */
    }
  },

  async verifyBackup(name) {
    try {
      showToast("starting backup verification...", "info");
      const res = await apiProtected("/backups/verify", {
        method: "POST",
        body: JSON.stringify({ backupName: name }),
      });
      this.trackJob(res.data?.jobId);
      showToast("backup verification started", "success");
    } catch (e) {
      /* handled */
    }
  },

  async restore(name) {
    if (
      !(await showConfirm(
        "restore backup",
        `⚠ DANGER: Restore from "${name}"?\n\nThis will:\n1. Stop PostgreSQL\n2. Delete current data\n3. Restore from this backup\n4. Restart PostgreSQL\n\nAll current data will be LOST.`,
        { danger: true, confirmText: "restore" },
      ))
    )
      return;
    try {
      showToast("restore started — PostgreSQL will restart...", "info");
      const res = await apiProtected("/backups/restore", {
        method: "POST",
        body: JSON.stringify({ backupName: name }),
      });
      this.trackJob(res.data?.jobId);
      showToast("restore in progress", "success");
    } catch (e) {
      showToast("restore failed: " + e.message, "error");
    }
  },

  // ===== PITR Modal =====
  showPITRModal() {
    document.getElementById("pitr-modal")?.remove();

    const overlay = document.createElement("div");
    overlay.id = "pitr-modal";
    overlay.className = "modal-overlay";
    overlay.innerHTML = `
            <div class="modal-dialog" style="width:460px">
                <div class="modal-header">
                    <span class="modal-title">point-in-time recovery (PITR)</span>
                    <button class="modal-close" id="pitr-close">&times;</button>
                </div>
                <div class="modal-body">
                    <div class="mono-xs dim" style="margin-bottom:12px;line-height:1.6">
                        Restore your database to any specific point in time.<br>
                        The system will automatically select the best base backup and replay WAL logs.<br>
                        <span class="red">⚠ This is a DESTRUCTIVE operation. All current data will be replaced.</span>
                    </div>

                    <div style="margin-bottom:12px">
                        <label class="mono-xs dim" style="display:block;margin-bottom:4px">target date & time</label>
                        <input type="datetime-local" id="pitr-datetime" step="1"
                            style="width:100%;background:var(--bg-0);border:1px solid var(--border);
                            color:var(--text-1);padding:6px 8px;font-size:11px;font-family:var(--font)">
                    </div>

                    <div style="margin-bottom:12px">
                        <label class="mono-xs dim" style="display:block;margin-bottom:4px">
                            type <span class="red">PITR_CONFIRM</span> to proceed
                        </label>
                        <input type="text" id="pitr-confirm-input" placeholder="PITR_CONFIRM" autocomplete="off"
                            style="width:100%;background:var(--bg-0);border:1px solid var(--border);
                            color:var(--text-1);padding:6px 8px;font-size:11px;font-family:var(--font)">
                    </div>
                </div>
                <div class="modal-footer">
                    <button class="btn btn-sm" id="pitr-cancel">cancel</button>
                    <button class="btn btn-sm btn-danger" id="pitr-execute">
                        <i data-lucide="alert-triangle" class="icon-sm"></i> execute PITR
                    </button>
                </div>
            </div>
        `;
    document.body.appendChild(overlay);
    lucide.createIcons();

    // Set default datetime to current time
    const now = new Date();
    now.setMinutes(now.getMinutes() - now.getTimezoneOffset());
    document.getElementById("pitr-datetime").value = now
      .toISOString()
      .slice(0, 19);

    const cleanup = () => overlay.remove();
    document.getElementById("pitr-close").addEventListener("click", cleanup);
    document.getElementById("pitr-cancel").addEventListener("click", cleanup);
    overlay.addEventListener("click", (e) => {
      if (e.target === overlay) cleanup();
    });
    document
      .getElementById("pitr-execute")
      .addEventListener("click", () => this._executePITR(cleanup));
  },

  async _executePITR(cleanup) {
    const targetTime = document.getElementById("pitr-datetime")?.value;
    const confirmText = document
      .getElementById("pitr-confirm-input")
      ?.value?.trim();

    if (!targetTime) {
      showToast("select a target date & time", "error");
      return;
    }
    if (confirmText !== "PITR_CONFIRM") {
      showToast("type PITR_CONFIRM to proceed", "error");
      document.getElementById("pitr-confirm-input").style.borderColor =
        "var(--red)";
      return;
    }

    // datetime-local is in the browser's timezone; send an explicit UTC instant.
    const pgTimestamp = new Date(targetTime).toISOString();

    try {
      showToast("PITR restore initiated — PostgreSQL will restart...", "info");
      const res = await apiProtected("/backups/restore", {
        method: "POST",
        body: JSON.stringify({ backupName: "LATEST", targetTime: pgTimestamp }),
      });
      this.trackJob(res.data?.jobId);
      showToast("PITR in progress", "success");
      cleanup();
    } catch (e) {
      showToast("PITR failed: " + e.message, "error");
    }
  },

  async renderJobStatus() {
    const el = document.getElementById("backup-job-status");
    if (!el) return;
    if (!this._jobId) {
      el.innerHTML = "";
      return;
    }
    try {
      const job = await JobUI.get(this._jobId);
      el.innerHTML = renderJobSummary(job, {
        showDownload: job?.type === "backup_verify",
      });
      if (job.status === "succeeded") this.loadBackups();
      if (job.status !== "running" && this._poller) {
        clearInterval(this._poller);
        this._poller = null;
      }
    } catch (e) {
      el.innerHTML = `<div class="card"><span class="mono-xs red">${escHtml(e.message)}</span></div>`;
    }
  },

  trackJob(jobId) {
    if (!jobId) return;
    this._jobId = jobId;
    this.renderJobStatus();
    if (this._poller) clearInterval(this._poller);
    this._poller = setInterval(() => this.renderJobStatus(), 3000);
  },
};
