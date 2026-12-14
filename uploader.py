import json
import os
import shutil
import subprocess
import threading
import time
import zipfile
from datetime import datetime
from pathlib import Path
import tkinter as tk
from tkinter import ttk, filedialog, messagebox, scrolledtext


# ---------- constants ----------
SCRIPT_DIR = Path(__file__).parent.resolve()
RC_FILE = SCRIPT_DIR / ".uploadrc.json"

SELF_EXCLUDES = {
    "upload.py",
    "uploader.py",
    ".uploadrc.json",
    ".uploadrc",
    "upload.bat",
    "upload.ps1",
    "upload-gui.ps1",
    "NekoGo-upload",
    "nekogo-backup",
    "__pycache__",
    ".upload_cache",
}

DEFAULT_SETTINGS = {
    "src": str(SCRIPT_DIR),
    "repo": "https://github.com/xenonama/nekogo.git",
    "exdirs": ".git,source,dist,node_modules,build,bin,target",
    "exfiles": "*.exe,*.dll,*.sys,*.syso,*.log,*.tmp,*.zip,*.pdb,*.map",
    "commit": "NekoGo: Update source",
    "dry": False,
    "incremental": True,
    "progress": True,
    "netcheck": True,
    "browser": False,
    "proxy_on": False,
    "proxy_url": "socks5://127.0.0.1:1080",
    "extra_exdirs": [],
    "extra_exfiles": [],
}


def load_settings():
    if RC_FILE.exists():
        try:
            with open(RC_FILE, "r", encoding="utf-8") as f:
                data = json.load(f)
            merged = DEFAULT_SETTINGS.copy()
            if isinstance(data, dict):
                merged.update(data)
            return merged
        except Exception:
            return DEFAULT_SETTINGS.copy()
    return DEFAULT_SETTINGS.copy()


def save_settings(settings):
    try:
        with open(RC_FILE, "w", encoding="utf-8") as f:
            json.dump(settings, f, indent=2, ensure_ascii=False)
    except Exception:
        pass


# ---------- command helpers ----------
def run_cmd(args, cwd=None, capture=True):
    try:
        proc = subprocess.run(
            args,
            cwd=cwd,
            capture_output=capture,
            text=True,
            encoding="utf-8",
            errors="replace",
            shell=False,
        )
        return proc.returncode, proc.stdout or "", proc.stderr or ""
    except FileNotFoundError:
        return 127, "", f"Command not found: {args[0]}"
    except Exception as e:
        return 1, "", str(e)


# ---------- uploader core ----------
class Uploader:
    def __init__(self, settings, log_cb, progress_cb):
        self.s = settings
        self.log = log_cb
        self.progress = progress_cb
        self.start_time = None
        self.proxy_applied = False
        self.prev_http = None
        self.prev_https = None

    def _log(self, msg, level="info"):
        self.log(msg, level)

    def _progress(self, step, pct, detail=""):
        self.progress(step, pct, detail)

    def _git(self, args, cwd):
        """Run Git and raise on failure."""
        rc, out, err = run_cmd(["git", *args], cwd=str(cwd))
        if rc != 0:
            detail = err.strip() or out.strip() or f"exit code {rc}"
            raise RuntimeError(f"git {' '.join(args)} failed: {detail}")
        return out.strip()

    @staticmethod
    def _normalized_remote(url):
        # Do not log remote URLs: they may contain credentials.
        return url.strip().rstrip("/").removesuffix(".git").lower()

    def _apply_proxy(self):
        if not self.s.get("proxy_on") or not self.s.get("proxy_url", "").strip():
            return

        url = self.s["proxy_url"].strip()

        rc, out, _ = run_cmd(["git", "config", "--global", "--get", "http.proxy"])
        if rc == 0:
            self.prev_http = out.strip()

        rc, out, _ = run_cmd(["git", "config", "--global", "--get", "https.proxy"])
        if rc == 0:
            self.prev_https = out.strip()

        # Mark before writing, so a partially applied proxy is restored if
        # the second config command fails.
        self.proxy_applied = True
        self._log("[proxy] Applying configured proxy to Git temporarily", "info")

        rc, _, err = run_cmd(["git", "config", "--global", "http.proxy", url])
        if rc != 0:
            self._restore_proxy()
            raise RuntimeError(f"Could not configure temporary Git proxy: {err.strip()}")

        rc, _, err = run_cmd(["git", "config", "--global", "https.proxy", url])
        if rc != 0:
            self._restore_proxy()
            raise RuntimeError(f"Could not configure temporary Git proxy: {err.strip()}")

    def _restore_proxy(self):
        if not self.proxy_applied:
            return

        self._log("[proxy] Restoring previous Git proxy settings", "info")
        run_cmd(["git", "config", "--global", "--unset", "http.proxy"])
        run_cmd(["git", "config", "--global", "--unset", "https.proxy"])

        if self.prev_http:
            run_cmd(["git", "config", "--global", "http.proxy", self.prev_http])
        if self.prev_https:
            run_cmd(["git", "config", "--global", "https.proxy", self.prev_https])

        self.proxy_applied = False

    def _prepare_clone(self):
        src = Path(self.s["src"]).resolve()
        temp_repo = (src.parent / "NekoGo-upload").resolve()

        # Refuse to create or reuse the upload clone inside the source tree.
        try:
            temp_repo.relative_to(src)
        except ValueError:
            pass
        else:
            raise RuntimeError(
                f"Refusing to use {temp_repo}: it is inside the source tree"
            )

        self._progress("clone", 10, "Preparing clone...")
        self._log("[1/6] Preparing clone...", "info")

        if temp_repo.exists() and (temp_repo / ".git").exists():
            actual_remote = self._git(["remote", "get-url", "origin"], temp_repo)
            expected_remote = self.s["repo"].strip()

            if self._normalized_remote(actual_remote) != self._normalized_remote(expected_remote):
                raise RuntimeError(
                    "The existing upload clone has a different origin. "
                    "Rename or remove NekoGo-upload, then retry."
                )

            branch = self._git(["branch", "--show-current"], temp_repo)
            if branch != "main":
                raise RuntimeError(
                    f"The existing upload clone is on branch {branch!r}, not 'main'. "
                    "Rename or remove NekoGo-upload, then retry."
                )

            status = self._git(
                ["status", "--porcelain", "--untracked-files=all"],
                temp_repo,
            )
            if status:
                raise RuntimeError(
                    "The existing upload clone has local changes. "
                    "Review or remove NekoGo-upload before retrying."
                )

            if self.s.get("incremental", True):
                self._log("[1/6] Updating verified clone...", "info")
                self._git(["fetch", "--prune", "origin", "main"], temp_repo)
                self._git(["reset", "--hard", "origin/main"], temp_repo)
                self._progress("clone", 20, "Clone ready")
                return temp_repo

            self._log("[1/6] Removing existing verified clone...", "warn")
            shutil.rmtree(temp_repo)
            if temp_repo.exists():
                raise RuntimeError(f"Could not remove existing clone: {temp_repo}")

        elif temp_repo.exists():
            raise RuntimeError(
                f"{temp_repo} exists but is not a Git clone. "
                "Rename or remove it before retrying."
            )

        self._log("[1/6] Cloning configured repository...", "info")
        self._git(
            [
                "clone",
                "--branch",
                "main",
                "--single-branch",
                self.s["repo"],
                str(temp_repo),
            ],
            src.parent,
        )

        actual_remote = self._git(["remote", "get-url", "origin"], temp_repo)
        if self._normalized_remote(actual_remote) != self._normalized_remote(self.s["repo"]):
            raise RuntimeError(
                "The cloned repository origin does not match the configured URL."
            )

        self._log("[1/6] Cloned and verified", "ok")
        self._progress("clone", 20, "Clone ready")
        return temp_repo

    def _backup(self, temp_repo):
        self._progress("backup", 30, "Backing up...")
        self._log("[2/6] Backing up...", "info")
        try:
            backup_dir = temp_repo.parent / "nekogo-backup"
            backup_dir.mkdir(exist_ok=True)
            ts = datetime.now().strftime("%Y%m%d-%H%M%S")
            zip_path = backup_dir / f"nekogo-backup-{ts}.zip"

            with zipfile.ZipFile(zip_path, "w", zipfile.ZIP_DEFLATED) as zf:
                for p in temp_repo.rglob("*"):
                    if p.is_file() and ".git" not in p.parts:
                        zf.write(p, p.relative_to(temp_repo))

            self._log(f"[2/6] Backup created: {zip_path}", "ok")
        except Exception as e:
            self._log(f"[2/6] Backup failed (continuing): {e}", "warn")

        self._progress("backup", 40, "Backup done")

    def _clear_tracked(self, temp_repo):
        self._progress("clear", 45, "Clearing tracked files...")
        self._log("[3/6] Clearing tracked files...", "info")
        self._git(["rm", "-rf", ".", "--quiet"], temp_repo)
        self._log("[3/6] Cleared", "ok")

    def _copy_files(self, temp_repo):
        self._progress("copy", 50, "Copying files...")
        self._log("[4/6] Copying files...", "info")

        if self.s.get("dry"):
            self._log(
                f"[4/6] DRY-RUN: would copy {self.s['src']} -> {temp_repo}",
                "warn",
            )
            self._progress("copy", 75, "Copy skipped (dry run)")
            return

        src = Path(self.s["src"]).resolve()
        if not src.is_dir():
            raise RuntimeError(f"Source folder is not a directory: {src}")

        exdirs = [
            x.strip()
            for x in self.s.get("exdirs", "").split(",")
            if x.strip()
        ]
        exfiles = [
            x.strip()
            for x in self.s.get("exfiles", "").split(",")
            if x.strip()
        ]

        exdirs += list(self.s.get("extra_exdirs") or [])
        exfiles += list(self.s.get("extra_exfiles") or [])

        # Always exclude Git metadata and uploader state.
        if ".git" not in exdirs:
            exdirs.append(".git")

        for name in SELF_EXCLUDES:
            candidate = src / name
            if candidate.is_dir():
                if name not in exdirs:
                    exdirs.append(name)
            elif name not in exfiles:
                exfiles.append(name)

        self._log(f"[4/6] Excluded directories: {exdirs}", "dim")
        self._log(f"[4/6] Excluded files: {exfiles}", "dim")

        args = [
            "robocopy",
            str(src),
            str(temp_repo),
            "/E",
            "/NFL",
            "/NDL",
            "/NJH",
            "/NJS",
        ]

        for directory in exdirs:
            args += ["/XD", str(src / directory)]
        for filename in exfiles:
            args += ["/XF", filename]

        rc, _, err = run_cmd(args)
        # Robocopy exit codes 0..7 indicate success or successful copying
        # with differences; 8+ indicates a failure.
        if rc >= 8:
            raise RuntimeError(f"robocopy failed (code {rc}): {err.strip()}")

        self._log("[4/6] Copied", "ok")
        self._progress("copy", 75, "Copy complete")

    def _commit_and_push(self, temp_repo):
        self._progress("commit", 80, "Checking changes...")
        self._log("[5/6] Checking changes...", "info")

        self._git(["add", "-A"], temp_repo)

        rc, _, err = run_cmd(
            ["git", "diff", "--cached", "--quiet"],
            cwd=str(temp_repo),
        )
        if rc not in (0, 1):
            raise RuntimeError(f"git diff failed: {err.strip() or rc}")

        has_changes = rc == 1

        if has_changes:
            if self.s.get("dry"):
                self._log(
                    f"[5/6] DRY-RUN: would commit '{self.s['commit']}'",
                    "warn",
                )
            else:
                self._git(
                    ["commit", "-m", self.s["commit"]],
                    temp_repo,
                )
                self._log("[5/6] Committed", "ok")
        else:
            self._log("[5/6] Nothing to commit", "dim")

        self._progress("commit", 90, "Commit done")

        self._progress("push", 95, "Pushing...")
        if self.s.get("dry"):
            self._log("[6/6] DRY-RUN: would push", "warn")
            self._log("DRY RUN COMPLETE", "ok")
            return False

        if not has_changes:
            self._log("[6/6] No changes; skipping push", "dim")
            return False

        # Force-push is intentionally disabled: it can overwrite remote
        # history, including commits not present in the source folder.
        if self.s.get("force"):
            raise RuntimeError(
                "Force push is disabled for safety. Resolve remote changes "
                "with Git before uploading."
            )

        self._log("[6/6] Pushing to GitHub...", "info")
        self._git(["push", "origin", "main"], temp_repo)
        self._progress("push", 100, "Push done")
        return True

    def _restore_clone(self, temp_repo):
        """Return the temporary clone to origin/main after an unpushed run."""
        if not temp_repo or not (temp_repo / ".git").exists():
            return

        try:
            self._git(["reset", "--hard", "origin/main"], temp_repo)
            self._git(["clean", "-fd"], temp_repo)
            self._log("[cleanup] Temporary clone reset to origin/main", "dim")
        except Exception as e:
            self._log(
                f"[cleanup] Could not reset temporary clone: {e}. "
                "Review NekoGo-upload before retrying.",
                "warn",
            )

    def _report(self, temp_repo):
        rc, out, _ = run_cmd(
            ["git", "rev-parse", "--short", "HEAD"],
            cwd=str(temp_repo),
        )
        commit_hash = out.strip() if rc == 0 else "?"
        elapsed = int(time.time() - self.start_time) if self.start_time else 0

        files_count = 0
        total_bytes = 0
        for p in temp_repo.rglob("*"):
            if p.is_file() and ".git" not in p.parts:
                files_count += 1
                try:
                    total_bytes += p.stat().st_size
                except OSError:
                    pass

        report = {
            "repo": self.s["repo"],
            "commit": commit_hash,
            "files": files_count,
            "sizeMB": round(total_bytes / (1024 * 1024), 1),
            "durationS": elapsed,
        }
        self._log(json.dumps(report, ensure_ascii=False), "report")
        return report

    def run(self):
        self.start_time = time.time()
        temp_repo = None
        pushed = False

        try:
            src = Path(self.s["src"]).expanduser().resolve()
            if not src.is_dir():
                raise RuntimeError(f"Source folder not found or not a directory: {src}")
            if not self.s.get("repo", "").strip():
                raise RuntimeError("Repository URL is required.")
            if not self.s.get("commit", "").strip():
                raise RuntimeError("Commit message is required.")

            self.s["src"] = str(src)
            self._apply_proxy()

            self._progress("pre", 5, "Scanning source...")
            self._log("[pre] Checking source...", "info")

            if self.s.get("netcheck"):
                self._log("[pre] Checking GitHub connectivity...", "info")
                rc, _, _ = run_cmd(
                    ["git", "ls-remote", "--heads", self.s["repo"], "main"]
                )
                if rc != 0:
                    raise RuntimeError(
                        "Cannot reach the repository or read its main branch."
                    )
                self._log("[pre] Repository reachable", "ok")

            temp_repo = self._prepare_clone()
            self._backup(temp_repo)
            self._clear_tracked(temp_repo)
            self._copy_files(temp_repo)
            pushed = self._commit_and_push(temp_repo)
            self._report(temp_repo)

            if pushed:
                self._log("UPLOAD OK", "ok")
            elif self.s.get("dry"):
                self._log("DRY RUN COMPLETE — no commit was pushed", "warn")
            else:
                self._log("UPLOAD SKIPPED — no changes", "warn")

            return True

        except Exception as e:
            self._log(f"UPLOAD FAILED: {e}", "err")
            return False

        finally:
            # A dry run and any unsuccessful upload must not leave the
            # temporary clone in the cleared/partially copied state.
            if temp_repo is not None and not pushed:
                self._restore_clone(temp_repo)
            self._restore_proxy()


# ---------- GUI ----------
class UploaderGUI:
    def __init__(self, root):
        self.root = root
        self.settings = load_settings()
        self.root.title("NekoGo - Upload to GitHub")
        self.root.geometry("820x900")
        self.root.configure(bg="#1e1e1e")

        style = ttk.Style()
        style.theme_use("clam")
        style.configure("TLabel", background="#1e1e1e", foreground="#c8c8c8")
        style.configure("TFrame", background="#1e1e1e")
        style.configure("TLabelframe", background="#1e1e1e", foreground="#ffffff")
        style.configure("TLabelframe.Label", background="#1e1e1e", foreground="#ffffff")

        self.extra_exdirs = list(self.settings.get("extra_exdirs") or [])
        self.extra_exfiles = list(self.settings.get("extra_exfiles") or [])

        self._build_ui()

    def _build_ui(self):
        pad = {"padx": 10, "pady": 4}

        # Source folder
        frm = ttk.Frame(self.root)
        frm.pack(fill="x", **pad)
        ttk.Label(frm, text="Source folder", width=16).pack(side="left")
        self.var_src = tk.StringVar(value=self.settings["src"])
        ttk.Entry(frm, textvariable=self.var_src).pack(side="left", fill="x", expand=True)
        ttk.Button(frm, text="...", command=self._browse_src).pack(
            side="left", padx=(4, 0)
        )

        # Repository URL
        frm = ttk.Frame(self.root)
        frm.pack(fill="x", **pad)
        ttk.Label(frm, text="Repository URL", width=16).pack(side="left")
        self.var_repo = tk.StringVar(value=self.settings["repo"])
        ttk.Entry(frm, textvariable=self.var_repo).pack(side="left", fill="x", expand=True)

        # Base exclusions
        frm = ttk.Frame(self.root)
        frm.pack(fill="x", **pad)
        ttk.Label(frm, text="Base exclude folders", width=16).pack(side="left")
        self.var_exdirs = tk.StringVar(value=self.settings["exdirs"])
        ttk.Entry(frm, textvariable=self.var_exdirs).pack(
            side="left", fill="x", expand=True
        )

        frm = ttk.Frame(self.root)
        frm.pack(fill="x", **pad)
        ttk.Label(frm, text="Base exclude files", width=16).pack(side="left")
        self.var_exfiles = tk.StringVar(value=self.settings["exfiles"])
        ttk.Entry(frm, textvariable=self.var_exfiles).pack(
            side="left", fill="x", expand=True
        )

        # Extra ignores
        lab = ttk.LabelFrame(self.root, text="Extra ignores (GUI)")
        lab.pack(fill="x", **pad)

        frm = ttk.Frame(lab)
        frm.pack(fill="x", pady=4, padx=4)
        ttk.Label(frm, text="Ignore folders", width=16).pack(side="left")
        self.list_dirs = tk.Listbox(
            frm, height=4, bg="#2a2a2a", fg="#ffffff",
            selectbackground="#444444",
        )
        self.list_dirs.pack(side="left", fill="x", expand=True)
        btn_frame = ttk.Frame(frm)
        btn_frame.pack(side="left", padx=4)
        ttk.Button(btn_frame, text="+ Add", command=self._add_dir).pack(fill="x")
        ttk.Button(btn_frame, text="- Remove", command=self._remove_dir).pack(fill="x")

        frm = ttk.Frame(lab)
        frm.pack(fill="x", pady=4, padx=4)
        ttk.Label(frm, text="Ignore files", width=16).pack(side="left")
        self.list_files = tk.Listbox(
            frm, height=4, bg="#2a2a2a", fg="#ffffff",
            selectbackground="#444444",
        )
        self.list_files.pack(side="left", fill="x", expand=True)
        btn_frame2 = ttk.Frame(frm)
        btn_frame2.pack(side="left", padx=4)
        ttk.Button(btn_frame2, text="+ Add", command=self._add_file).pack(fill="x")
        ttk.Button(btn_frame2, text="- Remove", command=self._remove_file).pack(fill="x")

        self._refresh_lists()

        # Commit message
        frm = ttk.Frame(self.root)
        frm.pack(fill="x", **pad)
        ttk.Label(frm, text="Commit message", width=16).pack(side="left")
        self.var_commit = tk.StringVar(value=self.settings["commit"])
        ttk.Entry(frm, textvariable=self.var_commit).pack(
            side="left", fill="x", expand=True
        )

        # Toggles
        frm = ttk.Frame(self.root)
        frm.pack(fill="x", **pad)
        self.var_dry = tk.BooleanVar(value=self.settings["dry"])
        self.var_inc = tk.BooleanVar(value=self.settings["incremental"])
        self.var_progress = tk.BooleanVar(value=self.settings["progress"])
        self.var_net = tk.BooleanVar(value=self.settings["netcheck"])
        self.var_browser = tk.BooleanVar(value=self.settings["browser"])

        for text, var in [
            ("Dry run", self.var_dry),
            ("Incremental", self.var_inc),
            ("Progress", self.var_progress),
            ("Net check", self.var_net),
            ("Open browser", self.var_browser),
        ]:
            tk.Checkbutton(
                frm,
                text=text,
                variable=var,
                bg="#1e1e1e",
                fg="#ffffff",
                selectcolor="#333333",
                activebackground="#1e1e1e",
            ).pack(side="left", padx=4)

        # Proxy
        frm = ttk.Frame(self.root)
        frm.pack(fill="x", **pad)
        self.var_proxy_on = tk.BooleanVar(value=self.settings["proxy_on"])
        tk.Checkbutton(
            frm,
            text="Use Proxy",
            variable=self.var_proxy_on,
            bg="#1e1e1e",
            fg="#ffffff",
            selectcolor="#333333",
            activebackground="#1e1e1e",
            command=self._toggle_proxy,
        ).pack(side="left")

        self.var_proxy_url = tk.StringVar(value=self.settings["proxy_url"])
        self.entry_proxy = ttk.Entry(frm, textvariable=self.var_proxy_url, width=40)
        self.entry_proxy.pack(side="left", padx=4)
        self.entry_proxy.configure(
            state="normal" if self.var_proxy_on.get() else "disabled"
        )
        ttk.Label(frm, text="e.g. socks5://127.0.0.1:1080").pack(side="left", padx=4)

        # Progress
        frm = ttk.Frame(self.root)
        frm.pack(fill="x", **pad)
        ttk.Label(frm, text="Progress", width=16).pack(side="left")
        self.progress = ttk.Progressbar(
            frm, orient="horizontal", mode="determinate", maximum=100
        )
        self.progress.pack(side="left", fill="x", expand=True)

        self.var_step = tk.StringVar(value="Idle")
        ttk.Label(self.root, textvariable=self.var_step, foreground="#9ab").pack(
            fill="x", padx=10
        )

        # Log
        frm = ttk.Frame(self.root)
        frm.pack(fill="both", expand=True, **pad)
        self.log = scrolledtext.ScrolledText(
            frm,
            bg="#141414",
            fg="#c8ffc8",
            insertbackground="#c8ffc8",
            font=("Consolas", 9),
            wrap="word",
            state="disabled",
        )
        self.log.pack(fill="both", expand=True)
        for tag, color in {
            "ok": "#78dc78",
            "warn": "#e6c864",
            "err": "#f07878",
            "info": "#a0c8f0",
            "dim": "#a0a0a0",
            "report": "#b4b4ff",
        }.items():
            self.log.tag_config(tag, foreground=color)

        # Buttons
        frm = ttk.Frame(self.root)
        frm.pack(fill="x", **pad)
        self.btn_upload = tk.Button(
            frm,
            text="Upload",
            bg="#287838",
            fg="white",
            activebackground="#3a9a4a",
            activeforeground="white",
            font=("Segoe UI", 9, "bold"),
            command=self._start_upload,
        )
        self.btn_upload.pack(side="left", padx=4, ipadx=20, ipady=4)
        tk.Button(frm, text="Clear log", command=self._clear_log).pack(
            side="left", padx=4
        )
        tk.Button(frm, text="Close", command=self.root.destroy).pack(
            side="right", padx=4
        )

    # ---------- browse helpers ----------
    def _browse_src(self):
        path = filedialog.askdirectory(initialdir=self.var_src.get())
        if path:
            self.var_src.set(path)

    def _add_dir(self):
        path = filedialog.askdirectory(initialdir=self.var_src.get())
        if not path:
            return

        src = Path(self.var_src.get()).resolve()
        selected = Path(path).resolve()
        try:
            entry = str(selected.relative_to(src)).replace("\\", "/")
        except ValueError:
            entry = str(selected)

        if entry not in self.extra_exdirs:
            self.extra_exdirs.append(entry)
            self._refresh_lists()

    def _add_file(self):
        path = filedialog.askopenfilename(initialdir=self.var_src.get())
        if not path:
            return

        src = Path(self.var_src.get()).resolve()
        selected = Path(path).resolve()
        try:
            entry = str(selected.relative_to(src)).replace("\\", "/")
        except ValueError:
            entry = str(selected)

        if entry not in self.extra_exfiles:
            self.extra_exfiles.append(entry)
            self._refresh_lists()

    def _remove_dir(self):
        selection = self.list_dirs.curselection()
        if selection:
            del self.extra_exdirs[selection[0]]
            self._refresh_lists()

    def _remove_file(self):
        selection = self.list_files.curselection()
        if selection:
            del self.extra_exfiles[selection[0]]
            self._refresh_lists()

    def _refresh_lists(self):
        self.list_dirs.delete(0, "end")
        for item in self.extra_exdirs:
            self.list_dirs.insert("end", item)

        self.list_files.delete(0, "end")
        for item in self.extra_exfiles:
            self.list_files.insert("end", item)

    def _toggle_proxy(self):
        self.entry_proxy.configure(
            state="normal" if self.var_proxy_on.get() else "disabled"
        )

    def _clear_log(self):
        self.log.configure(state="normal")
        self.log.delete("1.0", "end")
        self.log.configure(state="disabled")
        self.progress["value"] = 0
        self.var_step.set("Idle")

    def _write_log(self, msg, level="info"):
        def update():
            self.log.configure(state="normal")
            self.log.insert("end", msg + "\n", level)
            self.log.see("end")
            self.log.configure(state="disabled")

        self.root.after(0, update)

    def _set_progress(self, step, pct, detail=""):
        def update():
            self.progress["value"] = max(0, min(100, pct))
            self.var_step.set(f"{step} - {pct}% {detail}")

        self.root.after(0, update)

    def _start_upload(self):
        settings = {
            "src": self.var_src.get().strip(),
            "repo": self.var_repo.get().strip(),
            "exdirs": self.var_exdirs.get().strip(),
            "exfiles": self.var_exfiles.get().strip(),
            "commit": self.var_commit.get().strip(),
            "dry": bool(self.var_dry.get()),
            "incremental": bool(self.var_inc.get()),
            "progress": bool(self.var_progress.get()),
            "netcheck": bool(self.var_net.get()),
            "browser": bool(self.var_browser.get()),
            "proxy_on": bool(self.var_proxy_on.get()),
            "proxy_url": self.var_proxy_url.get().strip(),
            "extra_exdirs": list(self.extra_exdirs),
            "extra_exfiles": list(self.extra_exfiles),
        }

        if not settings["src"] or not settings["repo"]:
            messagebox.showerror(
                "Error",
                "Source folder and Repository URL are required.",
            )
            return

        if not settings["commit"]:
            messagebox.showerror("Error", "Commit message is required.")
            return

        save_settings(settings)
        self.btn_upload.configure(state="disabled")
        self._write_log("=== Starting upload ===", "info")

        def runner():
            uploader = Uploader(settings, self._write_log, self._set_progress)
            ok = uploader.run()

            def finish():
                self.btn_upload.configure(state="normal")
                if ok:
                    self._set_progress("done", 100, "Finished")
                    if settings["browser"]:
                        try:
                            import webbrowser
                            webbrowser.open(settings["repo"])
                        except Exception:
                            pass
                else:
                    self._set_progress("failed", 0, "See log")

            self.root.after(0, finish)

        threading.Thread(target=runner, daemon=True).start()


def main():
    root = tk.Tk()
    UploaderGUI(root)
    root.mainloop()


if __name__ == "__main__":
    main()