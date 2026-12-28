import { useEffect, useRef, useState } from "react";
import {
  AlertCircle,
  ArrowLeft,
  ArrowRight,
  ChevronDown,
  ChevronRight,
  CircleX,
  Download,
  File,
  Folder,
  FolderPlus,
  HardDrive,
  LockKeyhole,
  LogOut,
  Menu,
  MoreVertical,
  PanelLeftClose,
  PanelLeftOpen,
  Pencil,
  Plus,
  RefreshCw,
  Search,
  Trash2,
  Upload,
  Undo2,
  X,
} from "lucide-react";

type Session = { authenticated: boolean; user?: { role: "owner" } };
type Account = {
  id: string;
  email: string;
  status: "connected" | "reconnect_required" | "connecting" | "disconnected";
  statusMessage: string | null;
  storageUsedBytes: number | null;
  storageLimitBytes: number | null;
};
type DriveFile = {
  id: string;
  accountId: string;
  accountEmail?: string;
  parentId: string | null;
  name: string;
  mimeType: string;
  isFolder: boolean;
  sizeBytes: number | null;
  modifiedTime: string;
  webViewUrl?: string | null;
  trashed?: boolean;
};
type DriveWarning = { accountId: string; accountEmail: string; code: string; message: string };
type FolderCrumb = { id: string; name: string };
type TransferJob = {
  id: string;
  sourceAccountId: string;
  destinationAccountId: string;
  sourceFileId: string;
  sourceFileName: string;
  operation: "copy" | "move";
  state: "pending" | "running" | "done" | "failed";
  errorMessage?: string;
  progressBytes?: number;
  totalBytes?: number;
  retryCount: number;
  createdAt: string;
  updatedAt: string;
};
type UploadJob = {
  id: string;
  fileName: string;
  accountId: string;
  state: "uploading" | "processing" | "done" | "failed";
  loaded: number;
  total: number;
  errorMessage?: string;
};

async function api<T>(path: string, options?: RequestInit): Promise<T> {
  const response = await fetch(path, {
    credentials: "same-origin",
    ...options,
    headers: { "Content-Type": "application/json", ...(options?.headers ?? {}) },
  });
  const text = await response.text();
  const body = text ? JSON.parse(text) : {};
  if (!response.ok) throw new Error(body.message ?? "Something went wrong. Try again.");
  return body;
}

function createUploadId() {
  return `upload-${Date.now()}-${Math.random().toString(36).slice(2)}`;
}

export default function App() {
  const [session, setSession] = useState<Session | null>(null);
  const [error, setError] = useState<string | null>(null);
  useEffect(() => {
    api<Session>("/api/v1/auth/session")
      .then(setSession)
      .catch(() => setError("We couldn’t check your session. Refresh to try again."));
  }, []);
  if (error) return <Status title="Something went wrong" body={error} />;
  if (!session) return <Loading />;
  return session.authenticated ? <Home onSignOut={() => setSession({ authenticated: false })} /> : <SignIn onSignedIn={setSession} />;
}

function SignIn({ onSignedIn }: { onSignedIn: (session: Session) => void }) {
  const [password, setPassword] = useState("");
  const [show, setShow] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  async function submit(event: React.FormEvent) {
    event.preventDefault();
    if (!password) { setError("Enter your password to continue."); return; }
    setBusy(true);
    setError(null);
    try { onSignedIn(await api<Session>("/api/v1/auth/login", { method: "POST", body: JSON.stringify({ password }) })); }
    catch (cause) { setError(cause instanceof Error ? cause.message : "Unable to sign in."); }
    finally { setBusy(false); }
  }
  return <main className="auth-shell"><section className="auth-card" aria-labelledby="signin-title">
    <div className="brand-mark"><LockKeyhole size={18} /></div><p className="eyebrow">DriveDeck</p><h1 id="signin-title">Welcome back</h1>
    <p className="intro">Sign in to manage your connected Drive accounts.</p>
    <form onSubmit={submit} noValidate><label htmlFor="password">Owner password</label>
      <div className="input-wrap"><input id="password" type={show ? "text" : "password"} value={password} onChange={event => setPassword(event.target.value)} autoComplete="current-password" autoFocus aria-invalid={Boolean(error)} />
        <button className="icon-button" type="button" onClick={() => setShow(!show)} aria-label={show ? "Hide password" : "Show password"}>{show ? "Hide" : "Show"}</button>
      </div>
      {error && <p className="error-text" role="alert"><AlertCircle size={15} />{error}</p>}
      <button className="primary-button" type="submit" disabled={busy}>{busy ? "Signing in…" : "Sign in"}<ArrowRight size={16} /></button>
    </form><p className="secure-note">Your credentials stay on this server.</p>
  </section></main>;
}

function Home({ onSignOut }: { onSignOut: () => void }) {
  const [accounts, setAccounts] = useState<Account[]>([]);
  const [selectedAccount, setSelectedAccount] = useState<string | null>(null);
  const [mergedView, setMergedView] = useState(true);
  const [trashView, setTrashView] = useState(false);
  const [searchText, setSearchText] = useState("");
  const [searchQuery, setSearchQuery] = useState("");
  const [folders, setFolders] = useState<FolderCrumb[]>([]);
  const [files, setFiles] = useState<DriveFile[]>([]);
  const [driveWarnings, setDriveWarnings] = useState<DriveWarning[]>([]);
  const [nextCursor, setNextCursor] = useState<string | null>(null);
  const [loadingMore, setLoadingMore] = useState(false);
  const [loadingAccounts, setLoadingAccounts] = useState(true);
  const [loadingFiles, setLoadingFiles] = useState(false);
  const [loadingFolders, setLoadingFolders] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [connecting, setConnecting] = useState(false);
  const [sidebarOpen, setSidebarOpen] = useState(false);
  const [sidebarCollapsed, setSidebarCollapsed] = useState(false);
  const [passwordOpen, setPasswordOpen] = useState(false);
  const [previewFile, setPreviewFile] = useState<DriveFile | null>(null);
  const [renamingFile, setRenamingFile] = useState<DriveFile | null>(null);
  const [renameValue, setRenameValue] = useState("");
  const [movingFile, setMovingFile] = useState<DriveFile | null>(null);
  const [undoFile, setUndoFile] = useState<DriveFile | null>(null);
  const [busyFile, setBusyFile] = useState<string | null>(null);
  const [draggingFile, setDraggingFile] = useState<DriveFile | null>(null);
  const [openActionFileId, setOpenActionFileId] = useState<string | null>(null);
  const [transferJobs, setTransferJobs] = useState<TransferJob[]>([]);
  const [transferFile, setTransferFile] = useState<DriveFile | null>(null);
  const [transferDestination, setTransferDestination] = useState("");
  const [confirmNativeMove, setConfirmNativeMove] = useState(false);
  const [transferBusy, setTransferBusy] = useState(false);
  const [transferTrayOpen, setTransferTrayOpen] = useState(true);
  const [uploadJobs, setUploadJobs] = useState<UploadJob[]>([]);
  const [uploadAccountId, setUploadAccountId] = useState("");
  const [uploadDialogOpen, setUploadDialogOpen] = useState(false);
  const [uploadDialogAccountId, setUploadDialogAccountId] = useState("");
  const [pendingUploadFiles, setPendingUploadFiles] = useState<File[]>([]);
  const [createFolderOpen, setCreateFolderOpen] = useState(false);
  const [createFolderAccountId, setCreateFolderAccountId] = useState("");
  const [newFolderName, setNewFolderName] = useState("");
  const [creatingFolder, setCreatingFolder] = useState(false);
  const [refreshVersion, setRefreshVersion] = useState(0);
  const [orderBy, setOrderBy] = useState<"name" | "modifiedTime">("modifiedTime");
  const [orderDirection, setOrderDirection] = useState<"asc" | "desc">("desc");
  const loadMoreSentinel = useRef<HTMLDivElement>(null);
  const previousTransferJobs = useRef<TransferJob[] | null>(null);
  const hiddenTransferIds = useRef(new Set<string>());
  const recentDoneTransferIds = useRef(new Set<string>());
  const activeAccount = accounts.find(account => account.id === selectedAccount) ?? null;
  const uploadAccount = accounts.find(account => account.id === (uploadAccountId || selectedAccount)) ?? accounts.find(account => account.status === "connected") ?? null;

  async function loadTransferJobs() {
    try {
      const result = await api<{ jobs: TransferJob[] }>("/api/v1/drive/transfers");
      const previous = previousTransferJobs.current;
      if (previous === null) {
        for (const job of result.jobs) if (job.state === "done") hiddenTransferIds.current.add(job.id);
      }
      const newlyDone = previous ? result.jobs.filter(job => job.state === "done" && previous.some(old => old.id === job.id && old.state !== "done")) : [];
      for (const job of newlyDone) {
        recentDoneTransferIds.current.add(job.id);
        window.setTimeout(() => {
          recentDoneTransferIds.current.delete(job.id);
          hiddenTransferIds.current.add(job.id);
          setTransferJobs(current => current.filter(item => item.id !== job.id));
        }, 10000);
      }
      if (newlyDone.length > 0) {
        setRefreshVersion(version => version + 1);
        void loadAccounts();
      }
      previousTransferJobs.current = result.jobs;
      setTransferJobs(result.jobs.filter(job => !hiddenTransferIds.current.has(job.id) || recentDoneTransferIds.current.has(job.id)));
    } catch { /* The main file view remains usable if transfer polling fails. */ }
  }

  useEffect(() => {
    void loadTransferJobs();
    const timer = window.setInterval(() => void loadTransferJobs(), 2500);
    return () => window.clearInterval(timer);
  }, []);

  async function loadAccounts() {
    setLoadingAccounts(true);
    setError(null);
    try {
      const result = await api<{ accounts: Account[] }>("/api/v1/drive/accounts");
      setAccounts(result.accounts);
      setSelectedAccount(current => current && result.accounts.some(account => account.id === current) ? current : null);
      setUploadAccountId(current => current && result.accounts.some(account => account.id === current && account.status === "connected") ? current : result.accounts.find(account => account.status === "connected")?.id ?? "");
    } catch (cause) { setError(cause instanceof Error ? cause.message : "Unable to load accounts."); }
    finally { setLoadingAccounts(false); }
  }

  useEffect(() => { void loadAccounts(); }, []);
  useEffect(() => {
    if (!mergedView && !selectedAccount) { setFiles([]); setNextCursor(null); setLoadingFiles(false); setLoadingFolders(false); return; }
    let cancelled = false;
    setLoadingFiles(true);
    setError(null);
    setLoadingFolders(true);
    const makePath = (params: URLSearchParams) => mergedView ? `/api/v1/drive/files?${params}` : `/api/v1/drive/accounts/${selectedAccount}/files?${params}`;
    const applyScope = (params: URLSearchParams) => {
      if (mergedView) { if (searchQuery) params.set("query", searchQuery); }
      else { const parent = folders.at(-1)?.id; if (parent) params.set("parentId", parent); }
    };
    async function loadInitialFiles() {
      const folderItems: DriveFile[] = [];
      let folderCursor: string | null = null;
      let warnings: DriveWarning[] = [];
      do {
        const folderParams = new URLSearchParams({ pageSize: "1000", orderBy, orderDirection, trashed: String(trashView), foldersOnly: "true" });
        if (folderCursor) folderParams.set("cursor", folderCursor);
        applyScope(folderParams);
        const result = await api<{ files: DriveFile[]; nextCursor: string | null; warnings?: DriveWarning[] }>(makePath(folderParams));
        folderItems.push(...result.files);
        warnings = result.warnings ?? warnings;
        folderCursor = result.nextCursor;
      } while (folderCursor && !cancelled);
      if (cancelled) return;
      const fileParams = new URLSearchParams({ pageSize: "100", orderBy, orderDirection, trashed: String(trashView) });
      applyScope(fileParams);
      const result = await api<{ files: DriveFile[]; nextCursor: string | null; warnings?: DriveWarning[] }>(makePath(fileParams));
      if (!cancelled) {
        setFiles([...folderItems, ...result.files.filter(file => !file.isFolder)]);
        setNextCursor(result.nextCursor);
        setDriveWarnings(result.warnings ?? warnings);
      }
    }
    void loadInitialFiles()
      .catch(cause => { if (!cancelled) setError(cause instanceof Error ? cause.message : "Unable to load files."); })
      .finally(() => { if (!cancelled) { setLoadingFiles(false); setLoadingFolders(false); } });
    return () => { cancelled = true; };
  }, [selectedAccount, mergedView, folders, searchQuery, trashView, orderBy, orderDirection, refreshVersion]);

  async function loadMore() {
    if ((!mergedView && !selectedAccount) || !nextCursor || loadingMore) return;
    setLoadingMore(true);
    setError(null);
    const params = new URLSearchParams({ pageSize: "100", orderBy, orderDirection, cursor: nextCursor, trashed: String(trashView) });
    if (mergedView) {
      if (searchQuery) params.set("query", searchQuery);
    } else {
      const parent = folders.at(-1)?.id;
      if (parent) params.set("parentId", parent);
    }
    try {
      const path = mergedView ? `/api/v1/drive/files?${params}` : `/api/v1/drive/accounts/${selectedAccount}/files?${params}`;
      const result = await api<{ files: DriveFile[]; nextCursor: string | null; warnings?: DriveWarning[] }>(path);
      setFiles(current => [...current, ...result.files.filter(file => !file.isFolder)]);
      setNextCursor(result.nextCursor);
      setDriveWarnings(current => [...current.filter(item => !result.warnings?.some(next => next.accountId === item.accountId)), ...(result.warnings ?? [])]);
    } catch (cause) { setError(cause instanceof Error ? cause.message : "Unable to load more files."); }
    finally { setLoadingMore(false); }
  }

  useEffect(() => {
    const sentinel = loadMoreSentinel.current;
    if (!sentinel || !nextCursor || loadingMore || loadingFiles) return;
    const observer = new IntersectionObserver(entries => {
      if (entries.some(entry => entry.isIntersecting)) void loadMore();
    }, { rootMargin: "320px 0px" });
    observer.observe(sentinel);
    return () => observer.disconnect();
  }, [nextCursor, loadingMore, loadingFiles, selectedAccount, mergedView, folders, searchQuery, trashView, orderBy, orderDirection]);

  function openUploadDialog() {
    const destination = selectedAccount ?? uploadAccount?.id ?? accounts.find(account => account.status === "connected")?.id ?? "";
    setUploadDialogAccountId(destination);
    setPendingUploadFiles([]);
    setUploadDialogOpen(true);
  }

  function openCreateFolderDialog() {
    const destination = selectedAccount ?? uploadAccount?.id ?? accounts.find(account => account.status === "connected")?.id ?? "";
    setCreateFolderAccountId(destination);
    setNewFolderName("");
    setCreateFolderOpen(true);
  }

  async function createFolder(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!createFolderAccountId) return;
    setCreatingFolder(true);
    try {
      const csrf = await api<{ token: string }>("/api/v1/auth/csrf");
      const parentId = createFolderAccountId === selectedAccount ? folders.at(-1)?.id : undefined;
      await api(`/api/v1/drive/accounts/${createFolderAccountId}/folders`, {
        method: "POST",
        headers: { "X-CSRF-Token": csrf.token },
        body: JSON.stringify({ name: newFolderName, ...(parentId ? { parentId } : {}) }),
      });
      setCreateFolderOpen(false);
      refreshWorkspace();
    } catch (cause) { setError(cause instanceof Error ? cause.message : "Unable to create folder."); }
    finally { setCreatingFolder(false); }
  }

  function submitUploadDialog(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!uploadDialogAccountId || pendingUploadFiles.length === 0) return;
    const parentId = uploadDialogAccountId === selectedAccount ? folders.at(-1)?.id : undefined;
    void uploadFiles(pendingUploadFiles, uploadDialogAccountId, parentId);
    setUploadDialogOpen(false);
    setPendingUploadFiles([]);
  }

  async function startConnect(accountId?: string) {
    setConnecting(true);
    setError(null);
    try {
      const csrf = await api<{ token: string }>("/api/v1/auth/csrf");
      const path = accountId ? `/api/v1/drive/accounts/${accountId}/reconnect` : "/api/v1/drive/accounts/connect";
      const result = await api<{ authorizationUrl: string }>(path, { method: "POST", headers: { "X-CSRF-Token": csrf.token } });
      location.assign(result.authorizationUrl);
    } catch (cause) { setError(cause instanceof Error ? cause.message : "Unable to connect Google Drive."); setConnecting(false); }
  }

  async function signOut() {
    try {
      const csrf = await api<{ token: string }>("/api/v1/auth/csrf");
      await api("/api/v1/auth/logout", { method: "POST", headers: { "X-CSRF-Token": csrf.token } });
      onSignOut();
    } catch (cause) { setError(cause instanceof Error ? cause.message : "Unable to sign out."); }
  }

  async function changePassword(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const data = new FormData(event.currentTarget);
    try {
      const csrf = await api<{ token: string }>("/api/v1/auth/csrf");
      await api("/api/v1/auth/password", {
        method: "POST",
        headers: { "X-CSRF-Token": csrf.token },
        body: JSON.stringify({ currentPassword: data.get("currentPassword"), newPassword: data.get("newPassword") }),
      });
      setPasswordOpen(false);
      setError(null);
    } catch (cause) { setError(cause instanceof Error ? cause.message : "Unable to change password."); }
  }

  async function uploadFiles(filesToUpload: FileList | File[], accountId = uploadAccount?.id ?? selectedAccount, parentId = accountId === selectedAccount ? folders.at(-1)?.id : undefined) {
    if (!accountId) { setError("Choose a Drive account before uploading."); return; }
    for (const file of Array.from(filesToUpload)) {
      const uploadId = createUploadId();
      setUploadJobs(current => [{ id: uploadId, fileName: file.name, accountId, state: "uploading", loaded: 0, total: file.size }, ...current]);
      setBusyFile(file.name);
      try {
        const csrf = await api<{ token: string }>("/api/v1/auth/csrf");
        const params = new URLSearchParams();
        if (parentId) params.set("parentId", parentId);
        await new Promise<void>((resolve, reject) => {
          const xhr = new XMLHttpRequest();
          xhr.open("POST", `/api/v1/drive/accounts/${accountId}/files?${params}`);
          xhr.withCredentials = true;
          xhr.setRequestHeader("X-CSRF-Token", csrf.token);
          xhr.upload.onprogress = event => setUploadJobs(current => current.map(job => job.id === uploadId ? { ...job, loaded: event.loaded, total: event.lengthComputable ? event.total : file.size } : job));
          xhr.upload.onload = () => setUploadJobs(current => current.map(job => job.id === uploadId ? { ...job, state: "processing", loaded: file.size } : job));
          xhr.onload = () => {
            let response: { message?: string } = {};
            try { response = JSON.parse(xhr.responseText) as { message?: string }; } catch { /* An empty response is handled by status. */ }
            if (xhr.status >= 200 && xhr.status < 300) resolve();
            else reject(new Error(response.message ?? "Upload failed."));
          };
          xhr.onerror = () => reject(new Error("Network error while uploading."));
          xhr.onabort = () => reject(new Error("Upload was interrupted."));
          const form = new FormData();
          form.append("file", file, file.name);
          xhr.send(form);
        });
        setUploadJobs(current => current.map(job => job.id === uploadId ? { ...job, state: "done", loaded: file.size } : job));
        setRefreshVersion(version => version + 1);
        void loadAccounts();
      } catch (cause) {
        const message = cause instanceof Error ? cause.message : `Unable to upload ${file.name}.`;
        setUploadJobs(current => current.map(job => job.id === uploadId ? { ...job, state: "failed", errorMessage: message } : job));
        setError(message);
      }
    }
    setBusyFile(null);
  }

  function refreshWorkspace() {
    setRefreshVersion(version => version + 1);
    void loadAccounts();
  }

  async function dismissTransfer(job: TransferJob) {
    try {
      const csrf = await api<{ token: string }>("/api/v1/auth/csrf");
      await api(`/api/v1/drive/transfers/${job.id}`, { method: "DELETE", headers: { "X-CSRF-Token": csrf.token } });
      hiddenTransferIds.current.add(job.id);
      setTransferJobs(current => current.filter(item => item.id !== job.id));
    } catch (cause) { setError(cause instanceof Error ? cause.message : "Unable to remove transfer."); }
  }

  function dismissUpload(id: string) {
    setUploadJobs(current => current.filter(job => job.id !== id));
  }

  async function renameFile() {
    if (!renamingFile) return;
    const file = renamingFile;
    const name = renameValue.trim();
    if (!name || name === file.name) { setRenamingFile(null); return; }
    try {
      setBusyFile(file.id);
      const csrf = await api<{ token: string }>("/api/v1/auth/csrf");
      await api(`/api/v1/drive/accounts/${file.accountId}/files/${file.id}`, { method: "PATCH", headers: { "X-CSRF-Token": csrf.token }, body: JSON.stringify({ name }) });
      setRenamingFile(null);
      refreshWorkspace();
    } catch (cause) { setError(cause instanceof Error ? cause.message : "Unable to rename file."); }
    finally { setBusyFile(null); }
  }

  async function trashFile(file: DriveFile) {
    try {
      setBusyFile(file.id);
      const csrf = await api<{ token: string }>("/api/v1/auth/csrf");
      await api(`/api/v1/drive/accounts/${file.accountId}/files/${file.id}/trash`, { method: "POST", headers: { "X-CSRF-Token": csrf.token } });
      refreshWorkspace();
      setUndoFile(file);
      window.setTimeout(() => setUndoFile(current => current?.id === file.id ? null : current), 8000);
    } catch (cause) { setError(cause instanceof Error ? cause.message : "Unable to move file to trash."); }
    finally { setBusyFile(null); }
  }

  async function undoTrash() {
    if (!undoFile) return;
    const file = undoFile;
    try {
      setBusyFile(file.id);
      const csrf = await api<{ token: string }>("/api/v1/auth/csrf");
      const restored = await api<DriveFile>(`/api/v1/drive/accounts/${file.accountId}/files/${file.id}/restore`, { method: "POST", headers: { "X-CSRF-Token": csrf.token } });
      setUndoFile(null);
      refreshWorkspace();
    } catch (cause) { setError(cause instanceof Error ? cause.message : "Unable to restore file."); }
    finally { setBusyFile(null); }
  }

  async function moveFile(file: DriveFile, parentId: string, destinationAccountId: string) {
    if (file.accountId !== destinationAccountId) { setError("Move files within the same Drive account only."); return; }
    try {
      setBusyFile(file.id);
      const csrf = await api<{ token: string }>("/api/v1/auth/csrf");
      const moved = await api<DriveFile>(`/api/v1/drive/accounts/${file.accountId}/files/${file.id}/move`, { method: "POST", headers: { "X-CSRF-Token": csrf.token }, body: JSON.stringify({ parentId }) });
      void moved;
      refreshWorkspace();
    } catch (cause) { setError(cause instanceof Error ? cause.message : "Unable to move file."); }
    finally { setBusyFile(null); setDraggingFile(null); }
  }

  async function queueTransfer(operation: "copy" | "move") {
    if (!transferFile || !transferDestination) return;
    setTransferBusy(true);
    try {
      const csrf = await api<{ token: string }>("/api/v1/auth/csrf");
      await api<TransferJob>("/api/v1/drive/transfers", {
        method: "POST",
        headers: { "X-CSRF-Token": csrf.token },
        body: JSON.stringify({
          sourceAccountId: transferFile.accountId,
          destinationAccountId: transferDestination,
          sourceFileId: transferFile.id,
          operation,
          confirmNativeMove: confirmNativeMove && operation === "move",
        }),
      });
      setTransferFile(null);
      setConfirmNativeMove(false);
      await loadTransferJobs();
    } catch (cause) { setError(cause instanceof Error ? cause.message : "Unable to queue transfer."); }
    finally { setTransferBusy(false); }
  }

  async function retryTransfer(job: TransferJob) {
    try {
      const csrf = await api<{ token: string }>("/api/v1/auth/csrf");
      await api<TransferJob>(`/api/v1/drive/transfers/${job.id}/retry`, { method: "POST", headers: { "X-CSRF-Token": csrf.token } });
      await loadTransferJobs();
    } catch (cause) { setError(cause instanceof Error ? cause.message : "Unable to retry transfer."); }
  }

  function selectAccount(id: string) { setSelectedAccount(id); setMergedView(false); setTrashView(false); setFolders([]); setSearchQuery(""); setSearchText(""); }
  function showMergedFiles() { setSelectedAccount(null); setMergedView(true); setTrashView(false); setFolders([]); }
  function showTrash() { setSelectedAccount(null); setMergedView(true); setTrashView(true); setFolders([]); setSearchQuery(""); setSearchText(""); }
  function submitSearch(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setSelectedAccount(null);
    setMergedView(true);
    setTrashView(false);
    setFolders([]);
    setSearchQuery(searchText.trim());
  }
  const folderItems = files.filter(file => file.isFolder);
  const regularFiles = files.filter(file => !file.isFolder);

  function openFolder(file: DriveFile) {
    if (mergedView) {
      setSelectedAccount(file.accountId);
      setMergedView(false);
      setSearchQuery("");
      setSearchText("");
      setFolders([{ id: file.id, name: file.name }]);
      return;
    }
    setFolders(current => [...current, { id: file.id, name: file.name }]);
  }

  function dropOnFolder(event: React.DragEvent, folder: DriveFile) {
    if (event.dataTransfer.files.length > 0) {
      event.preventDefault();
      event.stopPropagation();
      void uploadFiles(event.dataTransfer.files, folder.accountId, folder.id);
      return;
    }
    const raw = event.dataTransfer.getData("application/x-drivedeck-file");
    if (raw) {
      event.preventDefault();
      event.stopPropagation();
      void moveFile(JSON.parse(raw) as DriveFile, folder.id, folder.accountId);
    }
  }
  const heading = trashView ? "Trash" : searchQuery ? "Search results" : mergedView ? "All files" : (folders.at(-1)?.name ?? activeAccount?.email ?? "All files");

  return <div className={`app-shell ${sidebarCollapsed ? "sidebar-collapsed" : ""}`}>
    {sidebarOpen && <button className="drawer-backdrop" aria-label="Close account menu" onClick={() => setSidebarOpen(false)} />}
    <aside className={`sidebar ${sidebarOpen ? "drawer-open" : ""}`}>
      <div className="sidebar-header"><span className="brand-dot" /><span className="sidebar-brand">DriveDeck</span></div>
      <nav aria-label="Drive accounts">
        <button className={`nav-item all-files-nav ${mergedView && !searchQuery ? "active" : ""}`} aria-label="All files" onClick={() => { showMergedFiles(); setSearchQuery(""); setSearchText(""); setSidebarOpen(false); }}><HardDrive size={15} /><span>All files</span></button>
        <button className={`nav-item trash-target ${trashView ? "active" : ""} ${draggingFile ? "drag-active" : ""}`} aria-label="Trash" onClick={() => { showTrash(); setSidebarOpen(false); }} onDragOver={event => { if (event.dataTransfer.types.includes("application/x-drivedeck-file")) event.preventDefault(); }} onDrop={event => { const raw = event.dataTransfer.getData("application/x-drivedeck-file"); if (raw) { event.preventDefault(); const file = JSON.parse(raw) as DriveFile; void trashFile(file); setSidebarOpen(false); } }}><Trash2 size={15} /><span>Trash</span></button>
        <div className="sidebar-section-label">Accounts</div>
        {loadingAccounts ? <div className="account-loading" aria-label="Loading accounts"><span className="skeleton line" /></div> : accounts.map(account => <button key={account.id} className={`account-nav ${selectedAccount === account.id ? "active" : ""} ${draggingFile && draggingFile.accountId !== account.id && !draggingFile.isFolder ? "transfer-target" : ""}`} onDragOver={event => { if (event.dataTransfer.types.includes("Files") || event.dataTransfer.types.includes("application/x-drivedeck-file")) event.preventDefault(); }} onDrop={event => { const raw = event.dataTransfer.getData("application/x-drivedeck-file"); if (raw) { event.preventDefault(); const file = JSON.parse(raw) as DriveFile; if (file.accountId !== account.id && !file.isFolder) { setTransferFile(file); setTransferDestination(account.id); setConfirmNativeMove(false); } setDraggingFile(null); setSidebarOpen(false); } else if (event.dataTransfer.files.length) { event.preventDefault(); void uploadFiles(event.dataTransfer.files, account.id, undefined); setSidebarOpen(false); } }} onClick={() => { selectAccount(account.id); setSidebarOpen(false); }}>
          <span className="account-avatar" aria-hidden="true">{account.email.slice(0, 1).toUpperCase()}</span><span className="account-details"><span className="account-email">{account.email}</span>
          {account.status === "reconnect_required" ? <span className="reconnect-label"><AlertCircle size={13} />Reconnect</span> : <Storage account={account} />}
          </span>
        </button>)}
        <button className="nav-item add-account" onClick={() => void startConnect()} disabled={connecting}><Plus size={15} /><span>Add account</span></button>
      </nav>
      <div className="sidebar-footer"><button className="text-button" onClick={() => setPasswordOpen(true)}>Change password</button><button className="text-button signout-button" onClick={() => void signOut()}><LogOut size={14} /><span>Sign out</span></button></div>
    </aside>
    <main className="content">
      <header className="topbar"><button className="sidebar-toggle" aria-label={sidebarCollapsed ? "Expand sidebar" : "Collapse sidebar"} title={sidebarCollapsed ? "Expand sidebar" : "Collapse sidebar"} onClick={() => setSidebarCollapsed(value => !value)}>{sidebarCollapsed ? <PanelLeftOpen size={17} /> : <PanelLeftClose size={17} />}</button><button className="mobile-menu" aria-label={sidebarOpen ? "Close accounts" : "Open accounts"} onClick={() => setSidebarOpen(!sidebarOpen)}>{sidebarOpen ? <X size={18} /> : <Menu size={18} />}</button><div className="breadcrumbs">{activeAccount && folders.length > 0 && <button onClick={() => setFolders([])}>{activeAccount.email}</button>}{folders.map((folder, index) => <span className="crumb" key={folder.id}><ChevronRight size={14} />{index === folders.length - 1 ? folder.name : <button onClick={() => setFolders(folders.slice(0, index + 1))}>{folder.name}</button>}</span>)}{!activeAccount && <span>{searchQuery ? "Search" : "All files"}</span>}</div>
        <form className="search-form" role="search" onSubmit={submitSearch}><Search size={15} /><input aria-label="Search filenames across accounts" placeholder="Search all accounts" value={searchText} onChange={event => setSearchText(event.target.value)} /><button type="submit">Search</button></form>
        {activeAccount?.status === "reconnect_required" && <button className="secondary-button" onClick={() => void startConnect(activeAccount.id)} disabled={connecting}><RefreshCw size={15} />Reconnect</button>}
      </header>
      <section className="file-view">
        <div className="page-heading"><div>{folders.length > 0 && <button className="back-button" onClick={() => setFolders(folders.slice(0, -1))}><ArrowLeft size={15} />Back</button>}<h1>{heading}</h1>{activeAccount && <p>{activeAccount.email}</p>}</div>
          <div className="page-actions"><button className="secondary-button" onClick={openUploadDialog} disabled={busyFile !== null}><Upload size={15} />Upload</button><button className="secondary-button" onClick={openCreateFolderDialog}><FolderPlus size={15} />New folder</button></div>
        </div>
        {error && <div className="inline-error" role="alert"><AlertCircle size={16} /><span>{error}</span><button className="text-button" onClick={() => activeAccount ? selectAccount(activeAccount.id) : void loadAccounts()}>Retry</button></div>}
        {driveWarnings.map(warning => <div className="inline-warning" role="status" key={warning.accountId}><AlertCircle size={16} /><span><strong>{warning.accountEmail}:</strong> {warning.message}</span>{warning.code === "drive_reconnect_required" && <button className="text-button" onClick={() => void startConnect(warning.accountId)}>Reconnect</button>}</div>)}
        {!loadingAccounts && accounts.length === 0 ? <section className="empty-state"><div className="empty-icon"><HardDrive size={22} /></div><h2>Connect a Google account to see your files.</h2><p>Use Add account in the sidebar to connect your Google Drive.</p></section> : <div className="file-content" onDragOver={event => { if (event.dataTransfer.types.includes("Files")) event.preventDefault(); }} onDrop={event => { if (event.dataTransfer.files.length && uploadAccount) { event.preventDefault(); const parentId = uploadAccount.id === selectedAccount ? folders.at(-1)?.id : undefined; void uploadFiles(event.dataTransfer.files, uploadAccount.id, parentId); } }}>
          {(folderItems.length > 0 || loadingFolders) && <section className="folder-section" aria-labelledby="folders-title"><header className="content-section-heading"><h2 id="folders-title">Folders</h2><span>{loadingFolders ? "Loading all folders…" : folderItems.length}</span></header><div className="folder-grid">{folderItems.map(folder => <button className="folder-tile" key={`${folder.accountId}:${folder.id}`} draggable onDragStart={event => { event.dataTransfer.setData("application/x-drivedeck-file", JSON.stringify(folder)); event.dataTransfer.effectAllowed = "move"; setDraggingFile(folder); }} onDragEnd={() => setDraggingFile(null)} onDragOver={event => { if (event.dataTransfer.types.includes("Files") || event.dataTransfer.types.includes("application/x-drivedeck-file")) event.preventDefault(); }} onDrop={event => dropOnFolder(event, folder)} onClick={() => openFolder(folder)}><Folder size={22} /><strong>{folder.name}</strong>{mergedView && <span>{folder.accountEmail ?? accounts.find(account => account.id === folder.accountId)?.email ?? "Drive"}</span>}</button>)}</div></section>}
          <section className="files-section" aria-labelledby="files-title"><header className="content-section-heading"><h2 id="files-title">Files</h2><span>{regularFiles.length}</span></header>{regularFiles.length === 0 && !loadingFiles ? <div className="folder-empty">{searchQuery ? "No files match your search." : activeAccount ? "This folder is empty. Drop files here to upload." : "No files found in connected accounts."}</div> : <table className="file-table"><thead><tr><th><button className="sort-button" onClick={() => { setOrderDirection(orderBy === "name" ? (orderDirection === "asc" ? "desc" : "asc") : "asc"); setOrderBy("name"); }}>Name{orderBy === "name" ? orderDirection === "asc" ? " ↑" : " ↓" : ""}</button></th>{mergedView && <th>Account</th>}<th><button className="sort-button" onClick={() => { setOrderDirection(orderBy === "modifiedTime" ? (orderDirection === "asc" ? "desc" : "asc") : "desc"); setOrderBy("modifiedTime"); }}>Modified{orderBy === "modifiedTime" ? orderDirection === "asc" ? " ↑" : " ↓" : ""}</button></th><th>Size</th><th aria-label="Actions" /></tr></thead><tbody>{loadingFiles ? [0, 1, 2, 3, 4].map(row => <tr className="loading-row" key={row}><td><span className="skeleton line" /></td><td><span className="skeleton line short" /></td><td><span className="skeleton line short" /></td><td /></tr>) : regularFiles.map(file => <tr key={`${file.accountId}:${file.id}`}><td><button className="file-name" draggable onDragStart={event => { event.dataTransfer.setData("application/x-drivedeck-file", JSON.stringify(file)); event.dataTransfer.effectAllowed = "move"; setDraggingFile(file); }} onDragEnd={() => setDraggingFile(null)} onClick={() => setPreviewFile(file)}><span className="file-icon"><File size={16} /></span>{file.name}</button></td>{mergedView && <td className="file-meta account-cell">{file.accountEmail ?? accounts.find(account => account.id === file.accountId)?.email ?? "—"}</td>}<td className="file-meta">{formatDate(file.modifiedTime)}</td><td className="file-meta">{formatSize(file.sizeBytes)}</td><td className="row-actions"><button className="icon-button row-menu-trigger" aria-label={`Actions for ${file.name}`} title="Actions" aria-expanded={openActionFileId === file.id} onClick={() => setOpenActionFileId(current => current === file.id ? null : file.id)}><MoreVertical size={16} /></button><div className={`action-menu ${openActionFileId === file.id ? "menu-open" : ""}`}><button onClick={() => { setOpenActionFileId(null); setPreviewFile(file); }}>Preview</button><a href={`/api/v1/drive/accounts/${file.accountId}/files/${file.id}/content`} download><Download size={14} />Download</a>{!file.trashed && <><button onClick={() => { setOpenActionFileId(null); setRenamingFile(file); setRenameValue(file.name); }} disabled={busyFile === file.id}><Pencil size={14} />Rename</button><button onClick={() => { setOpenActionFileId(null); setMovingFile(file); }} disabled={busyFile === file.id}><Folder size={14} />Move to folder</button><button onClick={() => { setOpenActionFileId(null); setTransferFile(file); setTransferDestination(""); setConfirmNativeMove(false); }}>Copy or move to account</button><button className="danger-menu-item" onClick={() => { setOpenActionFileId(null); void trashFile(file); }} disabled={busyFile === file.id}><Trash2 size={14} />Move to trash</button></>}{file.trashed && <button onClick={() => { setOpenActionFileId(null); setUndoFile(file); void undoTrash(); }} disabled={busyFile === file.id}><Undo2 size={14} />Restore</button>}</div></td></tr>)}</tbody></table>}</section>
          {nextCursor && <><div className="load-more-sentinel" ref={loadMoreSentinel} aria-hidden="true" />{loadingMore && <div className="loading-more-label" role="status">Loading more files…</div>}<div className="load-more"><button className="secondary-button" onClick={() => void loadMore()} disabled={loadingMore}>{loadingMore ? "Loading…" : "Load more files"}</button></div></>}
        </div>}
      </section>
    </main>
    {(transferJobs.length > 0 || uploadJobs.length > 0) && <section className={`transfer-tray ${transferTrayOpen ? "open" : "collapsed"}`} aria-label="Transfers and uploads"><header><button aria-expanded={transferTrayOpen} aria-controls="transfer-job-list" onClick={() => setTransferTrayOpen(open => !open)}><strong>Transfers & uploads</strong><span>{transferJobs.filter(job => job.state === "pending" || job.state === "running").length + uploadJobs.filter(job => job.state === "uploading" || job.state === "processing").length} active</span><ChevronDown size={15} /></button></header>{transferTrayOpen && <div className="transfer-job-list" id="transfer-job-list">
      {uploadJobs.map(job => { const account = accounts.find(item => item.id === job.accountId)?.email ?? "Drive"; const percent = job.total > 0 ? Math.min(100, Math.round(job.loaded / job.total * 100)) : undefined; const active = job.state === "uploading" || job.state === "processing"; return <article className="transfer-job" key={job.id}><div className="transfer-job-details"><strong>{job.fileName}</strong><span>Upload · {account}</span><small>{job.state === "failed" ? job.errorMessage : job.state === "processing" ? "Processing in Google Drive" : job.state === "done" ? "Complete" : `${formatSize(job.loaded)} / ${formatSize(job.total)}${percent === undefined ? "" : ` · ${percent}%`}`}</small>{active && <div className={`transfer-progress ${job.state === "processing" || percent === undefined ? "indeterminate" : ""}`} role="progressbar" aria-label={`Upload ${job.fileName}`} aria-valuemin={0} aria-valuemax={100} {...(job.state === "uploading" && percent !== undefined ? { "aria-valuenow": percent } : {})}><span style={job.state === "uploading" && percent !== undefined ? { width: `${percent}%` } : undefined} /></div>}</div>{!active && <button className="icon-button" aria-label={`Remove upload ${job.fileName}`} onClick={() => dismissUpload(job.id)}><X size={15} /></button>}</article>; })}
      {transferJobs.slice(0, 6).map(job => { const source = accounts.find(account => account.id === job.sourceAccountId)?.email ?? "Drive"; const destination = accounts.find(account => account.id === job.destinationAccountId)?.email ?? "Drive"; const hasProgress = job.totalBytes !== undefined && job.totalBytes > 0; const progressPercent = hasProgress ? Math.min(100, Math.round(((job.progressBytes ?? 0) / job.totalBytes!) * 100)) : undefined; return <article className="transfer-job" key={job.id}><div className="transfer-job-details"><strong>{job.sourceFileName || job.sourceFileId}</strong><span>{job.operation === "move" ? "Move" : "Copy"} · {source} → {destination}</span><small>{job.state}{job.errorMessage ? ` · ${job.errorMessage}` : ""}{progressPercent !== undefined ? ` · ${progressPercent}%` : ""}</small>{(job.state === "pending" || job.state === "running") && <div className={`transfer-progress ${progressPercent === undefined ? "indeterminate" : ""}`} role="progressbar" aria-label={`Transfer ${job.sourceFileName || job.sourceFileId}`} aria-valuemin={0} aria-valuemax={100} {...(progressPercent === undefined ? {} : { "aria-valuenow": progressPercent })}><span style={progressPercent === undefined ? undefined : { width: `${progressPercent}%` }} /></div>}</div>{job.state === "failed" && <button className="text-button" onClick={() => void retryTransfer(job)}>Retry</button>}{(job.state === "failed" || job.state === "done") && <button className="icon-button" aria-label={`Remove ${job.operation} ${job.sourceFileName}`} onClick={() => void dismissTransfer(job)}><X size={15} /></button>}</article>; })}
      </div>}</section>}
    {previewFile && <PreviewDialog file={previewFile} onClose={() => setPreviewFile(null)} />}
    {renamingFile && <div className="dialog-backdrop" role="presentation" onMouseDown={event => { if (event.target === event.currentTarget) setRenamingFile(null); }}><section className="password-dialog move-dialog" role="dialog" aria-modal="true" aria-labelledby="rename-title"><button className="dialog-close" aria-label="Close rename dialog" onClick={() => setRenamingFile(null)}><X size={17} /></button><h2 id="rename-title">Rename file</h2><form onSubmit={event => { event.preventDefault(); void renameFile(); }}><label htmlFor="rename-file-name">New file name</label><input id="rename-file-name" value={renameValue} onChange={event => setRenameValue(event.target.value)} maxLength={255} autoFocus required /><div className="transfer-actions"><button type="button" className="secondary-button" onClick={() => setRenamingFile(null)}>Cancel</button><button type="submit" className="primary-button" disabled={busyFile === renamingFile.id}>{busyFile === renamingFile.id ? "Saving…" : "Save"}</button></div></form></section></div>}
    {movingFile && <div className="dialog-backdrop" role="presentation" onMouseDown={event => { if (event.target === event.currentTarget) setMovingFile(null); }}><section className="password-dialog move-dialog" role="dialog" aria-modal="true" aria-labelledby="move-title"><button className="dialog-close" aria-label="Close move dialog" onClick={() => setMovingFile(null)}><X size={17} /></button><h2 id="move-title">Move to folder</h2><p>{movingFile.name}</p><button className="move-destination" onClick={() => { void moveFile(movingFile, "", movingFile.accountId); setMovingFile(null); }}>Drive root</button>{files.filter(file => file.isFolder && file.accountId === movingFile.accountId && file.id !== movingFile.id).map(folder => <button className="move-destination" key={folder.id} onClick={() => { void moveFile(movingFile, folder.id, movingFile.accountId); setMovingFile(null); }}><Folder size={15} />{folder.name}</button>)}</section></div>}
    {transferFile && <div className="dialog-backdrop" role="presentation" onMouseDown={event => { if (event.target === event.currentTarget) setTransferFile(null); }}><section className="password-dialog move-dialog" role="dialog" aria-modal="true" aria-labelledby="transfer-title"><button className="dialog-close" aria-label="Close transfer dialog" onClick={() => setTransferFile(null)}><X size={17} /></button><h2 id="transfer-title">Copy or move file</h2><p>{transferFile.name}</p><p className="transfer-route">From {accounts.find(account => account.id === transferFile.accountId)?.email ?? "Connected account"}</p><label htmlFor="transfer-destination">Destination account</label><select id="transfer-destination" className="upload-destination" value={transferDestination} onChange={event => setTransferDestination(event.target.value)}><option value="">Choose account</option>{accounts.filter(account => account.id !== transferFile.accountId && account.status === "connected").map(account => <option key={account.id} value={account.id}>{account.email}</option>)}</select>{transferDestination && (() => { const account = accounts.find(item => item.id === transferDestination); const free = account?.storageLimitBytes !== null && account?.storageLimitBytes !== undefined && account.storageUsedBytes !== null ? Math.max(0, account.storageLimitBytes - account.storageUsedBytes) : null; return <p className="transfer-storage">Available space: {formatSize(free)}</p>; })()}<p className="transfer-warning">Links, sharing settings, comments, and version history may not carry over.</p>{transferFile.mimeType.startsWith("application/vnd.google-apps.") && <label className="native-move-confirm"><input type="checkbox" checked={confirmNativeMove} onChange={event => setConfirmNativeMove(event.target.checked)} />For a move, confirm the original Google-native file can be moved to trash after verification.</label>}<div className="transfer-actions"><button className="secondary-button" onClick={() => void queueTransfer("copy")} disabled={!transferDestination || transferBusy}>{transferBusy ? "Queueing…" : "Copy"}</button><button className="primary-button" onClick={() => void queueTransfer("move")} disabled={!transferDestination || transferBusy || (transferFile.mimeType.startsWith("application/vnd.google-apps.") && !confirmNativeMove)}>{transferBusy ? "Queueing…" : "Move"}</button></div></section></div>}
    {uploadDialogOpen && <div className="dialog-backdrop" role="presentation" onMouseDown={event => { if (event.target === event.currentTarget) setUploadDialogOpen(false); }}><section className="password-dialog action-dialog" role="dialog" aria-modal="true" aria-labelledby="upload-dialog-title"><button className="dialog-close" aria-label="Close upload dialog" onClick={() => setUploadDialogOpen(false)}><X size={17} /></button><h2 id="upload-dialog-title">Upload files</h2><p>Choose a connected account and files to upload.</p><form onSubmit={submitUploadDialog}><label htmlFor="upload-dialog-account">Google Drive account</label><select id="upload-dialog-account" className="upload-destination" value={uploadDialogAccountId} onChange={event => setUploadDialogAccountId(event.target.value)} required><option value="">Choose account</option>{accounts.filter(account => account.status === "connected").map(account => <option key={account.id} value={account.id}>{account.email}</option>)}</select><div className="upload-target"><span>Target folder</span><strong>{uploadDialogAccountId === selectedAccount ? folders.map(folder => folder.name).join(" / ") || "My Drive" : "My Drive"}</strong></div><label htmlFor="upload-dialog-files">Files</label><input id="upload-dialog-files" type="file" multiple onChange={event => setPendingUploadFiles(Array.from(event.target.files ?? []))} /><p className="selected-files" aria-live="polite">{pendingUploadFiles.length === 0 ? "No files selected" : pendingUploadFiles.map(file => file.name).join(", ")}</p><div className="dialog-actions"><button type="button" className="secondary-button" onClick={() => setUploadDialogOpen(false)}>Cancel</button><button type="submit" className="primary-button" disabled={!uploadDialogAccountId || pendingUploadFiles.length === 0 || Boolean(busyFile)}><Upload size={15} />Upload{pendingUploadFiles.length > 1 ? ` ${pendingUploadFiles.length} files` : ""}</button></div></form></section></div>}
    {createFolderOpen && <div className="dialog-backdrop" role="presentation" onMouseDown={event => { if (event.target === event.currentTarget) setCreateFolderOpen(false); }}><section className="password-dialog action-dialog" role="dialog" aria-modal="true" aria-labelledby="create-folder-title"><button className="dialog-close" aria-label="Close create folder dialog" onClick={() => setCreateFolderOpen(false)}><X size={17} /></button><h2 id="create-folder-title">Create folder</h2><p>Choose where the new folder should be created.</p><form onSubmit={createFolder}><label htmlFor="create-folder-account">Google Drive account</label><select id="create-folder-account" className="upload-destination" value={createFolderAccountId} onChange={event => setCreateFolderAccountId(event.target.value)} required><option value="">Choose account</option>{accounts.filter(account => account.status === "connected").map(account => <option key={account.id} value={account.id}>{account.email}</option>)}</select><div className="upload-target"><span>Parent folder</span><strong>{createFolderAccountId === selectedAccount ? folders.map(folder => folder.name).join(" / ") || "My Drive" : "My Drive"}</strong></div><label htmlFor="new-folder-name">Folder name</label><input id="new-folder-name" value={newFolderName} onChange={event => setNewFolderName(event.target.value)} maxLength={255} required autoFocus /><div className="dialog-actions"><button type="button" className="secondary-button" onClick={() => setCreateFolderOpen(false)}>Cancel</button><button type="submit" className="primary-button" disabled={!createFolderAccountId || !newFolderName.trim() || creatingFolder}><FolderPlus size={15} />{creatingFolder ? "Creating…" : "Create folder"}</button></div></form></section></div>}
    {undoFile && <div className="undo-toast" role="status"><span>Moved “{undoFile.name}” to trash.</span><button onClick={() => void undoTrash()} disabled={busyFile === undoFile.id}><Undo2 size={15} />Undo</button><button className="toast-close" aria-label="Dismiss undo" onClick={() => setUndoFile(null)}><X size={15} /></button></div>}
    {passwordOpen && <div className="dialog-backdrop" role="presentation" onMouseDown={event => { if (event.target === event.currentTarget) setPasswordOpen(false); }}><section className="password-dialog" role="dialog" aria-modal="true" aria-labelledby="password-title"><button className="dialog-close" aria-label="Close" onClick={() => setPasswordOpen(false)}><X size={17} /></button><h2 id="password-title">Change password</h2><p>Enter your current password and choose a new one.</p><form onSubmit={changePassword}><label htmlFor="current-password">Current password</label><input id="current-password" name="currentPassword" type="password" autoComplete="current-password" required /><label htmlFor="new-password">New password</label><input id="new-password" name="newPassword" type="password" autoComplete="new-password" minLength={12} required /><button className="primary-button" type="submit">Save password</button></form></section></div>}
  </div>;
}

function PreviewDialog({ file, onClose }: { file: DriveFile; onClose: () => void }) {
  const source = `/api/v1/drive/accounts/${file.accountId}/files/${file.id}/content?preview=true`;
  const supportedType = (file.mimeType.startsWith("image/") && file.mimeType !== "image/svg+xml") || file.mimeType === "application/pdf" || file.mimeType.startsWith("text/") || file.mimeType.startsWith("audio/") || file.mimeType.startsWith("video/") || file.mimeType.startsWith("application/vnd.google-apps.");
  const largeForPreview = file.sizeBytes !== null && file.sizeBytes > 50 * 1024 * 1024;
  const supported = supportedType && !largeForPreview;
  const download = source.replace("preview=true", "preview=false");
  const account = file.accountEmail ?? "Connected account";
  const unavailableReason = largeForPreview ? "This file is too large to preview here." : file.mimeType === "image/svg+xml" ? "SVG previews are disabled because they can contain active content." : "This file type cannot be safely previewed in DriveDeck.";
  return <div className="dialog-backdrop preview-backdrop" role="presentation" onMouseDown={event => { if (event.target === event.currentTarget) onClose(); }}><section className="preview-dialog" role="dialog" aria-modal="true" aria-label={`Preview ${file.name}`}><header className="preview-header"><strong>{file.name}</strong>{file.webViewUrl && <a href={file.webViewUrl} target="_blank" rel="noreferrer">Open in Google Drive</a>}<a href={download} download><Download size={15} />Download</a><button className="dialog-close" aria-label="Close preview" onClick={onClose}><X size={17} /></button></header>{supported ? file.mimeType.startsWith("video/") ? <video controls src={source} /> : file.mimeType.startsWith("audio/") ? <audio controls src={source} /> : <iframe title={`Preview ${file.name}`} src={source} sandbox="allow-same-origin" /> : <div className="preview-unsupported"><File size={28} /><h2>Preview unavailable</h2><p>{unavailableReason}</p><dl className="file-detail-list"><div><dt>Type</dt><dd>{file.mimeType}</dd></div><div><dt>Size</dt><dd>{formatSize(file.sizeBytes)}</dd></div><div><dt>Modified</dt><dd>{formatDate(file.modifiedTime)}</dd></div><div><dt>Account</dt><dd>{account}</dd></div></dl><div className="preview-fallback-actions"><a className="primary-button" href={download} download><Download size={15} />Download file</a>{file.webViewUrl && <a className="secondary-button" href={file.webViewUrl} target="_blank" rel="noreferrer">Open in Google Drive</a>}</div></div>}</section></div>;
}

function Storage({ account }: { account: Account }) {
  const used = account.storageUsedBytes;
  const limit = account.storageLimitBytes;
  const ratio = used !== null && limit ? Math.min(100, (used / limit) * 100) : 0;
  return <span className="storage"><span className="storage-track"><span style={{ width: `${ratio}%` }} /></span><span>{formatSize(used)} of {formatSize(limit)} used</span></span>;
}

function formatSize(size: number | null) {
  if (size === null || !Number.isFinite(size)) return "—";
  if (size < 1024) return `${size} B`;
  const units = ["KB", "MB", "GB", "TB"];
  let value = size / 1024;
  let unit = 0;
  while (value >= 1024 && unit < units.length - 1) { value /= 1024; unit += 1; }
  return `${value.toFixed(value >= 10 ? 1 : 2)} ${units[unit]}`;
}

function formatDate(value: string) {
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? "—" : new Intl.DateTimeFormat(undefined, { dateStyle: "medium" }).format(date);
}

function Loading() { return <main className="auth-shell"><section className="auth-card loading-card"><div className="skeleton icon" /><div className="skeleton line short" /><div className="skeleton line" /><div className="skeleton field" /></section></main>; }
function Status({ title, body }: { title: string; body: string }) { return <main className="auth-shell"><section className="auth-card status-card"><div className="status-icon"><AlertCircle size={20} /></div><h1>{title}</h1><p className="intro">{body}</p><button className="secondary-button" onClick={() => location.reload()}>Refresh</button></section></main>; }
