"use strict";

// 文書の status の値を画面の表示名にする。知らない値はそのまま出す。
const STATUS_LABELS = { open: "未着手", tasking: "タスク化中", review: "承認待ち", tasked: "タスク化済", working: "作業中", interrupted: "中断", asking: "質問中", done: "完了", failed: "失敗", archived: "アーカイブ" };

// タスクの difficulty の値を画面の表示名にする。
const DIFFICULTY_LABELS = { standard: "標準", hard: "難しい" };

// タスク化中の要望か作業中のタスクがあるあいだ、一覧を読み直す間隔(ミリ秒)。
const POLL_INTERVAL = 1000;

// 一覧の絞り込みのプリセット。押すと、has が true を返す状態だけを選ぶ。
const FILTER_PRESETS = [
  { label: "すべて", has: () => true },
  { label: "未完了", has: (status) => status !== "done" && status !== "archived" },
  { label: "完了", has: (status) => status === "done" },
];

// 一覧の種類ごとの設定。statuses は取りうる状態を進む順に並べたもの。要望は編集でき、タスクは編集できない。どちらも削除できるのは未着手か失敗のときで、タスクは中断のときも削除できる。承認待ちのタスクは API では消せるが、画面では修正指示で直すので、削除ボタンを出さない。
const KINDS = {
  request: { api: "/api/requests", noun: "要望", icon: "ti-flag", editable: true, statuses: ["open", "tasking", "asking", "failed", "review", "tasked", "done", "archived"] },
  task: { api: "/api/tasks", noun: "タスク", icon: "ti-clipboard-check", editable: false, statuses: ["review", "open", "working", "interrupted", "asking", "failed", "done", "archived"] },
};
for (const [key, kind] of Object.entries(KINDS)) {
  kind.key = key;
  kind.list = document.getElementById(key + "-list");
  kind.empty = document.getElementById(key + "-empty");
  kind.error = document.getElementById(key + "-error");
  kind.items = [];
  kind.requested = 0; // 一覧を読み始めた回数
  kind.applied = 0; // 今の items を、何回目の読み込みで得たか。0 ならまだ読めていない
  kind.filterButton = document.getElementById(key + "-filter");
  kind.filterMenu = document.getElementById(key + "-filter-menu");
  // 一覧に出す状態。アーカイブしたものは、選ぶまで隠す。
  kind.shown = new Set(kind.statuses.filter((status) => status !== "archived"));
}

// リポジトリの絞り込み。要望・タスク・ツリーで共通。
const repoFilter = {
  repos: [], // 選択肢にするリポジトリ
  // 選択を外したリポジトリ。外した方を覚えるので、新しく現れたリポジトリは選択済みになる。
  hidden: new Set(),
  checks: new Map(), // リポジトリの名前からチェックボックスを引く
  button: document.getElementById("repo-filter"),
  label: document.getElementById("repo-filter-label"),
  menu: document.getElementById("repo-filter-menu"),
};

// fetch して、失敗ならサーバーの返した文言で例外にする。
async function api(url, options) {
  const res = await fetch(url, options);
  if (!res.ok) throw new Error((await res.text()).trim() || res.statusText);
  return res.status === 204 ? null : res.json();
}

// ---- 画面の状態の引き継ぎ ----

// 表示モード・枝の開閉・絞り込みをサーバーに保存し、次に起動したときに戻す。
// ウィンドウはポートが起動のたびに変わるので、ブラウザの保存領域ではなくサーバーのデータフォルダに置く。
const UI_STATE_URL = "/api/ui-state";

// 今の状態を保存する。続けて変えたときは最後の1回だけ送る。保存できなくても操作は続けられるので、ログに残すだけにする。
let saveTimer = 0;
function saveUIState() {
  clearTimeout(saveTimer);
  saveTimer = setTimeout(() => {
    const state = {
      treeMode,
      collapsed: [...collapsed],
      shown: Object.fromEntries(Object.entries(KINDS).map(([key, kind]) => [key, [...kind.shown]])),
      hiddenRepos: [...repoFilter.hidden],
    };
    api(UI_STATE_URL, { method: "PUT", headers: { "Content-Type": "application/json" }, body: JSON.stringify(state) })
      .catch((e) => console.error("画面の状態を保存できませんでした:", e));
  }, 300);
}

// 保存した状態を読んで戻す。読めないか形が違う項目は既定値のままにする。
async function loadUIState() {
  let state;
  try {
    state = await api(UI_STATE_URL);
  } catch (e) {
    console.error("画面の状態を読み込めませんでした:", e);
    return;
  }
  if (!state || typeof state !== "object") return;
  const isStrings = (v) => Array.isArray(v) && v.every((s) => typeof s === "string");
  for (const [key, kind] of Object.entries(KINDS)) {
    const shown = state.shown?.[key];
    // 知らない状態名が入っていれば、その種類は既定値にする。
    if (isStrings(shown) && shown.every((s) => kind.statuses.includes(s))) kind.shown = new Set(shown);
  }
  if (isStrings(state.hiddenRepos)) repoFilter.hidden = new Set(state.hiddenRepos);
  if (isStrings(state.collapsed)) for (const key of state.collapsed) collapsed.add(key);
  if (state.treeMode === true) setTreeMode(true);
}

// 編集できる状態なら true を返す。
function isEditable(status) {
  return status === "open" || status === "failed";
}

function docURL(kind, id) {
  return kind.api + "/" + encodeURIComponent(id);
}

function applyStatus(el, status) {
  el.className = "status status-" + status;
  el.textContent = STATUS_LABELS[status] ?? (status || "不明");
}

function showError(el, message) {
  el.textContent = message;
  el.hidden = false;
}

// 見出しの文字を text にし、前に一覧と同じアイコンを添える。
function setHeading(el, kind, text) {
  const icon = document.createElement("i");
  icon.className = "ti " + kind.icon;
  icon.setAttribute("aria-hidden", "true");
  el.replaceChildren(icon, text);
}

function go(hash) {
  location.hash = hash;
}

// 文書の詳細ページの URL の # 以降。
function pageHash(kind, id) {
  return "#/" + kind.key + "s/" + encodeURIComponent(id);
}

// ---- 一覧 ----

let pollTimer = null;

// 要望とタスクの一覧を読み直す。タスク化中の要望か作業中のタスクがあれば、終わるまで読み直し続ける。
async function loadAll() {
  clearTimeout(pollTimer);
  await Promise.all(Object.values(KINDS).map(loadList));
  const busy = KINDS.request.items.some((r) => r.status === "tasking") ||
    KINDS.task.items.some((t) => t.status === "working");
  if (busy) {
    pollTimer = setTimeout(loadAll, POLL_INTERVAL);
  }
  // 開いている詳細の状態が一覧と食い違ったら、詳細も読み直す。
  for (const view of [requestView, taskView]) {
    if (!view.detail || view.page.hidden) continue;
    view.renderLinks();
    view.renderStart();
    view.renderRevisionEditors();
    const item = view.kind.items.find((it) => it.id === view.detail.id);
    if (!item) {
      // 修正の反映で消えたタスクなど。
      if (view.kind.applied > 0) showDetail(view, view.detail.id);
      continue;
    }
    // 修正の反映では、タスクは承認待ちのまま中身が変わる。元の要望の状態が変わったら読み直す。
    const requestChanged = statusOf(KINDS.request.items, view.detail.request) !== view.requestStatus;
    if (item.status !== view.detail.status || requestChanged) view.reload();
  }
}

// 一覧の項目 items から id の状態を返す。無ければ undefined を返す。
function statusOf(items, id) {
  return items.find((it) => it.id === id)?.status;
}

// 一覧を読み直す。読めなければ理由を一覧に出して false を返す。
async function loadList(kind) {
  const turn = ++kind.requested;
  try {
    const items = await api(kind.api);
    // あとから読み始めた一覧を先に受け取っていたら、古い内容で戻さない。
    if (turn < kind.applied) return true;
    kind.applied = turn;
    kind.items = items;
    updateRepoOptions();
    updateFormRepoOptions();
    renderList(kind);
    for (const other of Object.values(KINDS)) if (other !== kind && other.applied > 0) renderList(other);
    kind.error.hidden = true;
    return true;
  } catch (e) {
    showError(kind.error, kind.noun + "を読み込めませんでした: " + e.message);
    return false;
  }
}

// 状態とリポジトリの両方の条件に合う項目なら true を返す。
function isShown(kind, item) {
  return isStatusShown(kind, item.status) && isRepoShown(item.repos || []);
}

// 一覧に出す状態なら true を返す。知らない状態は未完了とみなし、未完了の状態がすべて選ばれているときに出す。
function isStatusShown(kind, status) {
  if (kind.statuses.includes(status)) return kind.shown.has(status);
  return kind.statuses.every((s) => s === "done" || s === "archived" || kind.shown.has(s));
}

// 対象リポジトリのどれかが選ばれていれば true を返す。対象リポジトリが未定の項目は、選択肢がすべて選ばれているときに出す。
function isRepoShown(repos) {
  if (repos.length > 0) return repos.some((r) => !repoFilter.hidden.has(r));
  return !isRepoFiltering();
}

// 選択肢のリポジトリに、選択を外したものがあれば true を返す。
function isRepoFiltering() {
  return repoFilter.repos.some((r) => repoFilter.hidden.has(r));
}

function renderList(kind) {
  const items = kind.items.filter((it) => isShown(kind, it));
  kind.list.replaceChildren(...items.map((it) => {
    const li = document.createElement("li");
    const button = document.createElement("button");
    button.type = "button";
    const title = document.createElement("span");
    title.className = "doc-title";
    title.textContent = it.title;
    const status = document.createElement("span");
    applyStatus(status, it.status);
    button.append(title, status);
    button.addEventListener("click", () => go(pageHash(kind, it.id)));
    li.append(button, makeRowAction(kind, it));
    return li;
  }));
  kind.empty.textContent = kind.items.length > 0
    ? `絞り込みの条件に合う${kind.noun}はありません。`
    : `${kind.noun}はまだありません。`;
  kind.empty.hidden = items.length > 0;
  renderTree();
}

// ---- ツリー表示 ----

const treeToggle = document.getElementById("tree-toggle");
const treePanel = document.getElementById("tree-panel");
const treeList = document.getElementById("tree");
const treeEmpty = document.getElementById("tree-empty");
let treeMode = false;
// 折りたたんだ枝。リポジトリの枝はその名前(未定は空)を、要望の枝はリポジトリの名前と ID の組を覚える。
const collapsed = new Set();

// 一覧とツリーを切り替える。絞り込み・再生・追加のボタンとエラーは1つずつしか無いので、出す方へ移す。
function setTreeMode(on) {
  treeMode = on;
  const now = on ? "ツリー" : "リスト";
  document.getElementById("tree-toggle-icon").className = on ? "ti ti-list-tree" : "ti ti-list";
  document.getElementById("tree-toggle-label").textContent = now;
  treeToggle.title = treeToggle.ariaLabel = `表示の切り替え(今は${now})`;
  const { request, task } = KINDS;
  const taskActions = [playButton, task.filterButton];
  if (on) {
    document.getElementById("tree-request-actions").append(request.filterButton);
    document.getElementById("tree-task-actions").append(...taskActions);
    document.getElementById("tree-top").append(request.error, task.error, document.getElementById("request-add"));
  } else {
    request.list.parentElement.querySelector(".panel-header").append(request.filterButton);
    document.getElementById("task-actions").append(...taskActions);
    request.empty.before(request.error, document.getElementById("request-add"));
    task.empty.before(task.error);
  }
  for (const panel of document.querySelectorAll(".list-panel")) panel.hidden = on;
  treePanel.hidden = !on;
}

treeToggle.addEventListener("click", () => {
  setTreeMode(!treeMode);
  saveUIState();
});

// リポジトリ、要望、タスクの順の階層を描く。
// 要望の行は要望の絞り込み、タスクの行はタスクの絞り込みに従う。隠した要望のタスクは、置く場所が無いので出さない。
// 要望の絞り込みで選択を外したリポジトリの枝は出さない。
function renderTree() {
  const { request, task } = KINDS;
  const branches = new Map(); // リポジトリの名前(未定は空)から、その下の要望を引く
  for (const item of request.items) {
    if (!isShown(request, item)) continue;
    const repos = item.repos?.length ? item.repos.filter((r) => !repoFilter.hidden.has(r)) : [""];
    for (const repo of repos) {
      if (!branches.has(repo)) branches.set(repo, []);
      branches.get(repo).push(item);
    }
  }
  // 未定の枝は最後に置く。
  const repos = [...branches.keys()].sort((a, b) => (a === "") - (b === "") || a.localeCompare(b));
  const tasks = task.items.filter((t) => isShown(task, t));
  treeList.replaceChildren(...repos.map((repo) => {
    const requests = branches.get(repo).map((item) => {
      const li = document.createElement("li");
      const row = document.createElement("div");
      row.className = "tree-row";
      const link = makeTreeLink(request, item);
      li.append(row);
      const children = tasks.filter((t) => t.request === item.id && (t.repos || []).includes(repo));
      if (children.length === 0) {
        const space = document.createElement("span");
        space.className = "tree-space";
        row.append(space, link, makeRowAction(request, item));
        return li;
      }
      const list = document.createElement("ul");
      list.append(...children.map((child) => {
        const childItem = document.createElement("li");
        childItem.className = "tree-row";
        childItem.append(makeTreeLink(task, child), makeRowAction(task, child));
        return childItem;
      }));
      const toggle = makeFoldButton(JSON.stringify([repo, item.id]), list);
      toggle.setAttribute("aria-label", item.title + " のタスク");
      row.append(toggle, link, makeRowAction(request, item));
      li.append(list);
      return li;
    });
    const li = document.createElement("li");
    const list = document.createElement("ul");
    list.append(...requests);
    const toggle = makeFoldButton(repo, list);
    const repoIcon = document.createElement("i");
    repoIcon.className = "ti ti-database";
    repoIcon.setAttribute("aria-hidden", "true");
    const name = document.createElement("span");
    name.className = "doc-title";
    name.textContent = repo || "未定";
    toggle.append(repoIcon, name);
    toggle.classList.add("tree-repo");
    const head = document.createElement("div");
    head.className = "tree-row";
    head.append(toggle, makeRepoAction(repo));
    li.append(head, list);
    return li;
  }));
  treeEmpty.textContent = request.items.length > 0
    ? `絞り込みの条件に合う${request.noun}はありません。`
    : `${request.noun}はまだありません。`;
  treeEmpty.hidden = repos.length > 0 || request.applied === 0;
}

// 枝の list を開閉するボタンを作る。読み直しで描き直しても、開閉は collapsed から引き継ぐ。
function makeFoldButton(key, list) {
  const button = document.createElement("button");
  button.type = "button";
  button.className = "tree-fold";
  const icon = document.createElement("i");
  icon.setAttribute("aria-hidden", "true");
  button.append(icon);
  const apply = () => {
    const open = !collapsed.has(key);
    list.hidden = !open;
    icon.className = "ti " + (open ? "ti-chevron-down" : "ti-chevron-right");
    button.setAttribute("aria-expanded", String(open));
  };
  button.addEventListener("click", () => {
    if (!collapsed.delete(key)) collapsed.add(key);
    apply();
    saveUIState();
  });
  apply();
  return button;
}

// 要望かタスクの行。名前の右端に状態を出し、押すと詳細ページへ移る。
function makeTreeLink(kind, item) {
  const button = document.createElement("button");
  button.type = "button";
  button.className = "tree-link";
  const icon = document.createElement("i");
  icon.className = "ti " + kind.icon;
  icon.setAttribute("aria-hidden", "true");
  const title = document.createElement("span");
  title.className = "doc-title";
  title.textContent = item.title;
  const status = document.createElement("span");
  applyStatus(status, item.status);
  button.append(icon, title, status);
  button.addEventListener("click", () => go(pageHash(kind, item.id)));
  return button;
}

// リポジトリの行の右端の操作欄。押すと、そのリポジトリを対象にした要望の追加画面を開く。
// 対象が未定の枝(名前が空)は、位置をそろえるため空の欄だけ置く。
function makeRepoAction(repo) {
  const cell = document.createElement("span");
  cell.className = "row-action";
  if (!repo) return cell;
  const button = document.createElement("button");
  button.type = "button";
  button.className = "row-action-button";
  button.title = button.ariaLabel = repo + " の要望を追加";
  const icon = document.createElement("i");
  icon.className = "ti ti-flag-plus";
  icon.setAttribute("aria-hidden", "true");
  button.append(icon);
  button.addEventListener("click", () => {
    location.hash = "#/requests/new?repo=" + encodeURIComponent(repo);
  });
  cell.append(button);
  return cell;
}

// 行の右端の操作欄。完了なら「アーカイブ」、依存先が完了している未着手のタスクなら「開始」のボタンを置く。
// 操作が無い行も同じ幅の欄を置き、右端をそろえる。
function makeRowAction(kind, item) {
  const cell = document.createElement("span");
  cell.className = "row-action";
  let spec = null;
  if (item.status === "done") {
    spec = { icon: "ti-archive", label: "アーカイブ", run: () => archiveFromRow(kind, item) };
  } else if (item.status === "open" && kind === KINDS.task) {
    spec = { icon: "ti-player-play", label: "開始", run: () => startFromRow(kind, item) };
    if (hasUnfinishedDepends(item)) spec.blocked = "依存先が完了していないので開始できません";
  }
  if (!spec) return cell;
  const button = document.createElement("button");
  button.type = "button";
  button.className = "row-action-button";
  button.title = button.ariaLabel = spec.blocked || spec.label;
  button.disabled = !!spec.blocked;
  const icon = document.createElement("i");
  icon.className = "ti " + spec.icon;
  icon.setAttribute("aria-hidden", "true");
  button.append(icon);
  button.addEventListener("click", async (e) => {
    e.stopPropagation();
    button.disabled = true;
    kind.error.hidden = true;
    try {
      if (await spec.run()) await loadAll();
    } catch (err) {
      showError(kind.error, spec.label + "できませんでした: " + err.message);
    } finally {
      button.disabled = !!spec.blocked;
    }
  });
  cell.append(button);
  return cell;
}

// 行のアーカイブ。確認を挟み、やめたら false を返す。
async function archiveFromRow(kind, item) {
  const body = await chooseArchive(kind, item, { confirmFirst: true });
  if (body === null) return false;
  await postAction(kind, item.id, "/archive", body);
  return true;
}

// 行の開始。
async function startFromRow(kind, item) {
  await postAction(kind, item.id, "/start", {});
  return true;
}

// ---- 一覧の絞り込み ----

// 絞り込みのメニューを作る。プリセットは状態を選び直して閉じ、チェックボックスは開いたまま続けて選べる。
// 開閉は popover に任せる。メニューの外を押すか Esc でも閉じる。
function setupFilter(kind) {
  const presets = FILTER_PRESETS.map(({ label, has }) => {
    const button = document.createElement("button");
    button.type = "button";
    button.textContent = label;
    button.addEventListener("click", () => {
      kind.shown = new Set(kind.statuses.filter(has));
      renderFilter(kind);
      renderList(kind);
      saveUIState();
      kind.filterMenu.hidePopover();
    });
    return button;
  });
  kind.statusChecks = kind.statuses.map((status) => {
    const name = document.createElement("span");
    applyStatus(name, status);
    return makeFilterCheck(kind, status, name, (checked) => {
      if (checked) kind.shown.add(status);
      else kind.shown.delete(status);
    });
  });
  const statusSection = makeFilterSection("状態");
  statusSection.append(...presets, document.createElement("hr"), ...kind.statusChecks.map((check) => check.parentElement));
  kind.filterMenu.replaceChildren(statusSection);
  renderFilter(kind);
}

// メニューの中の、小さい見出しを付けた区切りを作る。
function makeFilterSection(title) {
  const section = document.createElement("div");
  section.className = "menu-section";
  section.setAttribute("role", "group");
  section.setAttribute("aria-label", title);
  const heading = document.createElement("div");
  heading.className = "menu-heading";
  heading.setAttribute("aria-hidden", "true");
  heading.textContent = title;
  section.append(heading);
  return section;
}

// 絞り込みのチェックボックスを作り、input を返す。表示する name と一緒に label に入れてある。
// 切り替えたら select で選択を覚え、一覧に反映する。
function makeFilterCheck(kind, value, name, select) {
  const label = document.createElement("label");
  const check = document.createElement("input");
  check.type = "checkbox";
  check.value = value;
  check.addEventListener("change", () => {
    select(check.checked);
    renderFilter(kind);
    renderList(kind);
    saveUIState();
  });
  label.append(check, name);
  return check;
}

// リポジトリの選択肢を、要望とタスクの全項目の対象リポジトリに合わせる。
// メニューを開いたまま読み直してもフォーカスを失わないように、残る選択肢は動かさず、増減した分だけを足し引きする。
function updateRepoOptions() {
  const f = repoFilter;
  const items = Object.values(KINDS).flatMap((kind) => kind.items);
  f.repos = [...new Set(items.flatMap((it) => it.repos || []))].sort((a, b) => a.localeCompare(b));
  for (const [repo, check] of f.checks) {
    if (f.repos.includes(repo)) continue;
    check.parentElement.remove();
    f.checks.delete(repo);
  }
  f.repos.forEach((repo, i) => {
    if (f.checks.has(repo)) return;
    const name = document.createElement("span");
    name.className = "menu-repo";
    name.textContent = repo;
    const label = document.createElement("label");
    const check = document.createElement("input");
    check.type = "checkbox";
    check.value = repo;
    check.addEventListener("change", () => {
      if (check.checked) f.hidden.delete(repo);
      else f.hidden.add(repo);
      renderRepoFilter();
      for (const kind of Object.values(KINDS)) renderList(kind);
      saveUIState();
    });
    label.append(check, name);
    f.checks.set(repo, check);
    f.menu.insertBefore(label, f.menu.children[i + 1] ?? null); // 先頭はボタン行
  });
  renderRepoFilter();
}

// リポジトリの選択をメニューとボタンの文字に反映する。
function renderRepoFilter() {
  const f = repoFilter;
  for (const [repo, check] of f.checks) check.checked = !f.hidden.has(repo);
  const selected = f.repos.filter((r) => !f.hidden.has(r));
  let text;
  if (f.repos.length > 0 && selected.length === f.repos.length) text = "すべて";
  else if (selected.length === 0) text = "なし";
  else if (selected.length === 1) text = selected[0];
  else text = `${selected[0]} +${selected.length - 1}`;
  f.label.textContent = text;
}

// 選んでいる状態をメニューとボタンに反映する。隠しているものがあるあいだは、ボタンを緑にする。
// アーカイブは最初から隠すので、それだけを隠しているあいだは緑にしない。
function renderFilter(kind) {
  for (const check of kind.statusChecks) check.checked = kind.shown.has(check.value);
  const filtering = kind.statuses.some((s) => s !== "archived" && !kind.shown.has(s));
  kind.filterButton.classList.toggle("active", filtering);
  kind.filterButton.title = kind.noun + "の絞り込み: " + (filtering ? "有効" : "無効");
}

// ---- タスクの再生・一時停止 ----

// 再生モードでは、依存先が完了したタスクから作業を始める。一時停止モードでは新しく始めない。
// ボタンのアイコンは変えず、再生モードのときは緑にして有効なことを表す。
const playButton = document.getElementById("task-play");
let playing = false;

function renderPlay() {
  playButton.setAttribute("aria-pressed", String(playing));
  playButton.title = playing ? "タスクの自動開始: 有効" : "タスクの自動開始: 無効";
  playButton.hidden = false;
}

async function loadPlay() {
  try {
    playing = (await api("/api/runner")).playing;
    renderPlay();
  } catch (e) {
    showError(KINDS.task.error, "モードを読み込めませんでした: " + e.message);
  }
}

playButton.addEventListener("click", async () => {
  playButton.disabled = true;
  try {
    const state = await api("/api/runner", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ playing: !playing }),
    });
    playing = state.playing;
    renderPlay();
    await loadAll();
  } catch (e) {
    showError(KINDS.task.error, "モードを切り替えられませんでした: " + e.message);
  } finally {
    playButton.disabled = false;
  }
});

// ---- 修正指示の自動保存 ----

// 入力が止まってから保存するまでの時間(ミリ秒)。
const SAVE_DELAY = 500;

// タスクの ID から、そのタスクへの修正指示の書きかけを引く。要望とタスクのどちらのページも、同じ書きかけを編集する。
// text は入力欄の内容、saved は最後に保存できた内容(保存に失敗して分からなければ null)、
// saving は保存中の Promise、error は保存に失敗した理由、changedAt は最後に入力か保存をした時点の draftClock。
const drafts = new Map();
// 入力と保存のたびに増やす。文書を読み始めたあとに書きかけが変わったかを見分けるのに使う。
let draftClock = 0;
// 承認か修正を始めようとしている要望の ID。始まるまでのあいだ、指示を書き換えさせない。
const submitting = new Set();

function draftOf(taskID) {
  let draft = drafts.get(taskID);
  if (!draft) {
    draft = { taskID, text: "", saved: "", timer: null, saving: null, error: "", changedAt: 0 };
    drafts.set(taskID, draft);
  }
  return draft;
}

// サーバーから読んだ修正指示を書きかけに反映する。since は読み始めたときの draftClock。
// 保存していない入力があるか、読み始めたあとに入力か保存をしていれば、読んだ内容の方が古いので使わない。
function receiveDraft(taskID, instruction, since) {
  const draft = draftOf(taskID);
  if (draft.saving || draft.text !== draft.saved || draft.changedAt > since) return;
  const text = instruction.replace(/\r\n?/g, "\n");
  // サーバーは前後の空白を除いて保存する。違いがそれだけなら、入力中の表示を変えない。
  if (draft.text.trim() === text.trim()) return;
  draft.text = draft.saved = text;
}

function editDraft(draft, text) {
  draft.text = text;
  draft.changedAt = ++draftClock;
  clearTimeout(draft.timer);
  draft.timer = setTimeout(() => saveDraft(draft), SAVE_DELAY);
  renderRevisions();
}

// 書きかけをすぐに保存し、最新の内容を保存できたら true を返す。
// 順番が入れ替わらないように、保存は1つのタスクにつき1つずつ送る。保存中に変わった内容は、終わってから続けて送る。
function saveDraft(draft) {
  clearTimeout(draft.timer);
  draft.saving ??= sendDraft(draft).finally(() => {
    draft.saving = null;
    renderRevisions();
  });
  return draft.saving;
}

async function sendDraft(draft) {
  while (draft.text !== draft.saved) {
    const text = draft.text;
    try {
      await putRevision(draft.taskID, text);
      draft.saved = text;
      draft.error = "";
    } catch (e) {
      // 届いてから失敗したかもしれないので、元の内容に戻しても保存し直すようにする。
      draft.saved = null;
      draft.error = "保存できませんでした: " + e.message;
      if (draft.text === text) return false;
    } finally {
      draft.changedAt = ++draftClock;
    }
  }
  return true;
}

function putRevision(taskID, text, options) {
  return api(docURL(KINDS.task, taskID) + "/revision", {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ instruction: text.trim() === "" ? "" : text }),
    ...options,
  });
}

// 保存していない書きかけを、入力が止まるのを待たずに保存する。
function saveAllDrafts() {
  for (const draft of drafts.values()) {
    if (draft.text !== draft.saved) saveDraft(draft);
  }
}

// 開いている詳細の、修正指示の入力欄とボタンを書きかけに合わせる。
function renderRevisions() {
  for (const view of [requestView, taskView]) {
    if (view.detail) view.renderRevisionEditors();
  }
}

document.addEventListener("visibilitychange", () => {
  if (document.hidden) saveAllDrafts();
});
// 画面を閉じるか読み直すと、送っている途中の保存は打ち切られる。閉じたあとも送り終わる形で送り直す。
window.addEventListener("pagehide", () => {
  for (const draft of drafts.values()) {
    if (draft.text !== draft.saved) putRevision(draft.taskID, draft.text, { keepalive: true }).catch(() => {});
  }
});

// タスク1件への修正指示の入力欄。titled なら、見出しにタスクの名前を出してタスクのページへつなぐ。
class RevisionEditor {
  constructor(taskID, titled) {
    this.draft = draftOf(taskID);
    this.titled = titled;
    this.root = document.getElementById("revision-template").content.firstElementChild.cloneNode(true);
    const $ = (cls) => this.root.querySelector("." + cls);
    this.el = { title: $("revision-title"), clear: $("revision-clear"), text: $("revision-text"), locked: $("revision-locked"), error: $("revision-error") };
    this.el.text.addEventListener("input", () => editDraft(this.draft, this.el.text.value));
    this.el.clear.addEventListener("click", () => this.clear());
  }

  clear() {
    if (!confirm(`「${this.title}」への修正指示を消します。よろしいですか？`)) return;
    editDraft(this.draft, "");
    saveDraft(this.draft);
    this.el.text.focus();
  }

  // 書きかけに合わせる。フォーカスとカーソルの位置を失わないように、変わったものだけを書き換える。
  render(title, editable) {
    const el = this.el;
    if (this.title !== title) {
      this.title = title;
      if (this.titled) {
        const a = document.createElement("a");
        a.href = pageHash(KINDS.task, this.draft.taskID);
        a.textContent = title;
        el.title.replaceChildren(makeIcon(KINDS.task.icon), a);
      } else {
        el.title.textContent = "修正指示";
      }
      el.text.setAttribute("aria-label", `「${title}」への修正指示`);
      el.clear.title = "修正指示を消す";
      el.clear.setAttribute("aria-label", `「${title}」への修正指示を消す`);
    }
    if (el.text.value !== this.draft.text) el.text.value = this.draft.text;
    el.text.readOnly = !editable;
    el.clear.disabled = !editable || this.draft.text === "";
    el.error.textContent = this.draft.error;
    el.error.hidden = this.draft.error === "";
  }
}

// ---- 詳細 ----

// 費用のメーターに出す処理の名前と色。どれでもない処理は、記録の名前のまま "" の色で出す。
const TOKEN_LABELS = { naming: "命名", tasking: "タスク化", implement: "実装", verify: "検証" };
const TOKEN_COLORS = { naming: "#9c6ade", tasking: "#2a6fdb", implement: "#2e9e5b", verify: "#e08a1e", "": "#888" };

function usageText(u) {
  return `${TOKEN_LABELS[u.label] ?? u.label} $${(u.cost ?? 0).toFixed(2)} (${u.tokens.toLocaleString("ja-JP")}トークン)`;
}

// 詳細のページ。要望とタスクで共用する。
class DetailView {
  constructor(kind, page) {
    this.kind = kind;
    this.detail = null;
    this.page = page;
    this.generation = 0; // 読み込みのたびに増やす。前の読み込みの結果で、あとの表示を上書きしないようにする。
    this.requestStatus = undefined; // タスクを読み始めたときの、元の要望の状態
    this.editors = new Map(); // タスクの ID から、並べている修正指示の入力欄を引く
    const root = page.querySelector(".page-inner");
    root.append(document.getElementById("detail-template").content.cloneNode(true));
    const $ = (cls) => root.querySelector("." + cls);
    this.el = {
      title: $("detail-title"), status: $("detail-status"), created: $("detail-created"),
      meter: $("token-meter"), tip: $("token-tip"),
      links: $("detail-links"), body: $("detail-body"), error: $("detail-error"),
      failure: $("detail-failure"), start: $("detail-start"), startNote: $("detail-start-note"), resume: $("detail-resume"), edit: $("detail-edit"), del: $("detail-delete"), discard: $("detail-discard"), close: $("detail-close"),
      questions: $("questions"), questionList: $("question-list"), answerError: $("answer-error"),
      approve: $("detail-approve"), revise: $("detail-revise"),
      review: $("review"), reviewHeading: $("review-heading"), revisionList: $("revision-list"), revisionEditors: $("revision-editors"),
      reports: $("reports"), reportList: $("report-list"), archive: $("detail-archive"),
      attachments: $("detail-attachments"), attachmentList: $("attachment-list"),
      answerButton: $("answer-button"),
    };
    this.el.meter.addEventListener("mousemove", (e) => this.pointMeter(e));
    this.el.meter.addEventListener("mouseleave", () => (this.el.tip.hidden = true));
    this.el.edit.addEventListener("click", () => go("#/requests/" + encodeURIComponent(this.detail.id) + "/edit"));
    this.el.del.addEventListener("click", () => this.remove(this.el.del));
    this.el.discard.addEventListener("click", () => this.remove(this.el.discard));
    this.el.start.addEventListener("click", () => this.advance(this.el.start, "/start", "始められませんでした"));
    this.el.resume.addEventListener("click", () => this.advance(this.el.resume, "/resume", "再開できませんでした"));
    this.el.approve.addEventListener("click", () => this.submitReview(this.el.approve, "/approve", "承認できませんでした"));
    this.el.revise.addEventListener("click", () => this.submitReview(this.el.revise, "/revise", "修正を始められませんでした"));
    this.el.archive.addEventListener("click", () => this.archive());
    this.el.answerButton.addEventListener("click", () => this.answer());
    this.el.questions.addEventListener("submit", (e) => {
      e.preventDefault();
      this.answer();
    });
  }

  // id の文書を読んで表示する。読めなければ例外にする。
  // 読んでいるあいだに次の読み込みが始まっていたら、何もしない。
  async load(id) {
    const generation = ++this.generation;
    const since = draftClock;
    const requests = KINDS.request.items;
    try {
      const detail = await api(docURL(this.kind, id));
      // 承認待ちの要望には、タスクの数だけ入力欄を出す。承認待ちになったあとに読んだ一覧なら、タスクがそろっている。
      if (this.kind === KINDS.request && detail.status === "review" && !(await loadList(KINDS.task))) {
        throw new Error("タスクを読み込めませんでした");
      }
      if (generation !== this.generation) return;
      this.requestStatus = statusOf(requests, detail.request);
      this.show(detail, since);
    } catch (e) {
      if (generation === this.generation) throw e;
    }
  }

  // サーバーから受け取った文書 detail を表示する。since は受け取り始めたときの draftClock。
  show(detail, since) {
    this.detail = detail;
    if (this.kind === KINDS.task) {
      receiveDraft(detail.id, detail.revision ?? "", since);
    } else {
      const pending = new Map(KINDS.task.items.filter((t) => t.request === detail.id).map((t) => [t.id, ""]));
      for (const r of detail.revisions || []) {
        if (r.task && !r.applied) pending.set(r.task, r.instruction);
      }
      for (const [taskID, text] of pending) receiveDraft(taskID, text, since);
    }
    this.render();
  }

  // 文書を読めなかったときに、前の表示を消して理由だけを出す。
  showLoadError(message) {
    this.detail = null;
    const el = this.el;
    setHeading(el.title, this.kind, this.kind.noun + "を開けませんでした");
    el.status.hidden = true;
    el.meter.hidden = true;
    el.tip.hidden = true;
    for (const e of [el.created, el.body]) e.textContent = "";
    el.body.hidden = true;
    el.attachments.hidden = true;
    el.questions.hidden = true;
    el.links.hidden = true;
    el.failure.hidden = true;
    el.start.hidden = true;
    el.startNote.hidden = true;
    el.approve.hidden = true;
    el.revise.hidden = true;
    el.archive.hidden = true;
    el.review.hidden = true;
    el.reports.hidden = true;
    el.edit.hidden = true;
    el.del.hidden = true;
    el.discard.hidden = true;
    showError(el.error, message);
  }

  async reload() {
    try {
      await this.load(this.detail.id);
    } catch (e) {
      showError(this.el.error, "読み直せませんでした: " + e.message);
    }
  }

  render() {
    const d = this.detail;
    const el = this.el;
    setHeading(el.title, this.kind, d.title);
    el.status.hidden = false;
    el.body.hidden = false;
    applyStatus(el.status, d.status);
    el.created.textContent = d.created ? "作成 " + d.created : "";
    this.renderMeter();
    // タスクの本文は、サーバーが Markdown から作った安全な HTML で出す。要望の本文は書かれたまま見せる。
    const formatted = this.kind === KINDS.task && d.bodyHtml !== undefined;
    el.body.classList.toggle("markdown", formatted);
    if (formatted) el.body.innerHTML = d.bodyHtml;
    else el.body.textContent = d.body;
    el.error.hidden = true;
    this.renderLinks();
    this.renderAttachments();
    this.renderQuestions();
    this.renderReview();
    this.renderReports();
    el.failure.hidden = !d.error;
    el.failure.textContent = "失敗した理由: " + d.error;
    // 編集は未着手か失敗のものだけ。タスク化を始めたあとに要望を書き換えると、タスクと食い違うため。
    const editable = isEditable(d.status);
    el.edit.hidden = !(editable && this.kind.editable);
    // 中断のタスクは、失敗と同じく作業が止まっているので削除できる。
    const interrupted = d.status === "interrupted";
    el.del.hidden = !(editable || interrupted);
    // 質問中と承認待ちの要望は破棄できる。そのタスクも一緒に消える。
    el.discard.hidden = !(this.kind === KINDS.request && (d.status === "asking" || d.status === "review"));
    // 失敗したものはやり直せる。未着手の要望もここから始められる。未着手のタスクは、再生モードで依存先の順に始める。
    const failed = d.status === "failed";
    this.renderStart();
    // 中断のタスクは、一時停止モードでも続きから再開できる。
    el.resume.hidden = !interrupted;
    el.archive.hidden = d.status !== "done";
  }

  // 日付の下に、その文書のための Claude の呼び出しの費用の比率を、処理ごとに色分けした横棒で出す。
  renderMeter() {
    const el = this.el;
    const usage = (this.detail.usage || []).filter((u) => u.cost > 0);
    const total = usage.reduce((sum, u) => sum + u.cost, 0);
    el.meter.hidden = total === 0;
    el.tip.hidden = true;
    el.meter.replaceChildren(...usage.map((u) => {
      const seg = document.createElement("span");
      seg.className = "token-segment";
      seg.style.flexGrow = String(u.cost);
      seg.style.background = TOKEN_COLORS[u.label] ?? TOKEN_COLORS[""];
      seg.dataset.tip = usageText(u);
      return seg;
    }));
    el.meter.setAttribute("aria-label", "費用: " + usage.map(usageText).join("、"));
  }

  // メーターの上のカーソルの近くに、指している区間の処理と費用とトークン数を出す。
  pointMeter(e) {
    const tip = this.el.tip;
    const seg = e.target.closest(".token-segment");
    if (!seg) {
      tip.hidden = true;
      return;
    }
    tip.textContent = seg.dataset.tip;
    tip.hidden = false;
    const gap = 12;
    const x = Math.min(e.clientX + gap, document.documentElement.clientWidth - tip.offsetWidth - 4);
    const y = e.clientY + gap + tip.offsetHeight > document.documentElement.clientHeight ? e.clientY - gap - tip.offsetHeight : e.clientY + gap;
    tip.style.left = Math.max(4, x) + "px";
    tip.style.top = y + "px";
  }

  // 開始ボタンの文言と、依存先が未完了のときの無効・案内文を整える。一覧を読み直したときにも呼ぶ。
  renderStart() {
    const d = this.detail, el = this.el;
    if (!d) return;
    const failed = d.status === "failed";
    // 未着手のタスクは、依存先がすべて完了していれば一時停止モードでも1件ずつ始められる。
    // アーカイブ済みは完了とみなし、一覧に無い依存先も完了とみなす(サーバーの Schedule と同じ)。
    const openTask = d.status === "open" && this.kind === KINDS.task;
    el.start.hidden = !(failed || d.status === "open");
    el.start.textContent = failed ? "やり直す" : openTask ? "開始する" : "タスク化を始める";
    const blocked = openTask && hasUnfinishedDepends(d);
    el.start.disabled = blocked;
    el.startNote.hidden = !blocked;
  }

  // 状態の下に、関係する文書へのリンクと対象リポジトリの名前を見出しごとに並べる。
  // 要望はその要望から作ったタスク、タスクは元の要望と依存先のタスク。
  // リンクの名前は一覧から探す。一覧に無ければ ID を出す。
  renderLinks() {
    const d = this.detail;
    const titleOf = (kind, id) => kind.items.find((it) => it.id === id)?.title ?? id;
    const rows = [];
    if (d && this.kind === KINDS.request) {
      rows.push(["対応するタスク:", KINDS.task.items.filter((t) => t.request === d.id).map((t) => [KINDS.task, t.id, t.title])]);
    } else if (d) {
      if (d.request) rows.push(["元の要望:", [[KINDS.request, d.request, titleOf(KINDS.request, d.request)]]]);
      rows.push(["依存先:", (d.depends || []).map((id) => [KINDS.task, id, titleOf(KINDS.task, id)])]);
    }
    // 対象リポジトリは開く先が無いので、リンクにせず名前だけを出す。
    if (d) rows.push(["対象リポジトリ:", d.repos || []]);
    if (d?.difficulty) rows.push(["難度:", [DIFFICULTY_LABELS[d.difficulty] ?? d.difficulty]]);
    const shown = rows.filter(([, links]) => links.length > 0);
    this.el.links.hidden = shown.length === 0;
    this.el.links.replaceChildren(...shown.flatMap(([label, links]) => {
      const l = document.createElement("span");
      l.textContent = label;
      const ul = document.createElement("ul");
      ul.className = "detail-links-list";
      ul.append(...links.map((link) => {
        const li = document.createElement("li");
        if (typeof link === "string") {
          li.textContent = link;
          return li;
        }
        const [kind, id, title] = link;
        const a = document.createElement("a");
        a.href = pageHash(kind, id);
        a.textContent = title;
        li.append(a);
        return li;
      }));
      return [l, ul];
    }));
  }

  // 本文の下に添付を並べる。画像とテキストは、押すとポップアップで中身を見られる。添付はタスクには無い。
  renderAttachments() {
    const d = this.detail;
    const list = d.attachments || [];
    this.el.attachments.hidden = list.length === 0;
    this.el.attachmentList.replaceChildren(...list.map((a) => makeAttachmentCard(a, attachmentURL(d.id, a.id))));
  }

  // 本文の下に質問を出す。質問中なら、未回答の質問に答える入力欄を出す。
  renderQuestions() {
    const questions = this.detail.questions || [];
    const asking = this.detail.status === "asking";
    this.el.questions.hidden = questions.length === 0;
    this.el.answerError.hidden = true;
    this.el.questionList.replaceChildren(...questions.map((q, i) => renderQuestion(q, i, asking)));
    this.el.answerButton.hidden = !(asking && questions.some((q) => !q.answer));
  }

  async answer() {
    const { answers, error } = collectAnswers(this.el.questionList);
    if (error) {
      showError(this.el.answerError, error);
      return;
    }
    this.el.answerButton.disabled = true;
    try {
      this.detail = await api(docURL(this.kind, this.detail.id) + "/answers", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ answers }),
      });
      // 回答したら、そのページで回答済みの表示にする。
      this.render();
      await loadAll();
    } catch (err) {
      showError(this.el.answerError, "回答できませんでした: " + err.message);
    } finally {
      this.el.answerButton.disabled = false;
    }
  }

  // 実装と検証の報告を、新しいものから順に並べる。
  renderReports() {
    const reports = [...(this.detail.reports || [])].reverse();
    this.el.reports.hidden = reports.length === 0;
    this.el.reportList.replaceChildren(...reports.map((r) => {
      const li = document.createElement("li");
      const label = document.createElement("strong");
      label.textContent = r.role === "verify" ? (r.passed ? "検証: 合格" : "検証: 不合格") : "実装";
      const text = document.createElement("div");
      text.textContent = r.text;
      li.append(label, text);
      return li;
    }));
  }

  // 出した修正指示を、対象のタスクの名前と一緒に並べる。承認待ちなら、入力欄と承認か修正のボタンも出す。
  // 承認待ちの要望の、タスクへの未反映の指示は、入力欄に出すので並べない。
  renderReview() {
    const reviewing = this.detail.status === "review";
    const listed = (this.detail.revisions || []).filter((r) => r.applied || !r.task || !reviewing);
    this.el.revisionList.hidden = listed.length === 0;
    this.el.revisionList.replaceChildren(...listed.map((r) => {
      const li = document.createElement("li");
      const label = document.createElement("div");
      label.className = "revision-label";
      label.textContent = (r.title || r.task || "要望全体") + (r.applied ? "" : reviewing ? "（未反映）" : "（反映中）");
      const text = document.createElement("div");
      text.textContent = r.instruction;
      li.append(label, text);
      return li;
    }));
    this.renderRevisionEditors();
  }

  // 修正指示の入力欄とボタンを、今のタスクと書きかけに合わせる。
  // 入力中のフォーカスを失わないように、入力欄は作り直さず、増減した分だけを足し引きする。
  renderRevisionEditors() {
    const d = this.detail;
    const el = this.el;
    const reviewing = d.status === "review";
    const onRequest = this.kind === KINDS.request;
    const tasks = !reviewing ? [] : onRequest ? KINDS.task.items.filter((t) => t.request === d.id) : [d];
    // タスクは反映中も承認待ちのままなので、書き換えてよいかは元の要望の状態で決める。
    const requestID = onRequest ? d.id : d.request;
    const requestStatus = onRequest ? d.status : statusOf(KINDS.request.items, requestID);
    const editable = requestStatus === "review" && !submitting.has(requestID);
    for (const [id, editor] of this.editors) {
      if (tasks.some((t) => t.id === id)) continue;
      editor.root.remove();
      this.editors.delete(id);
    }
    tasks.forEach((t, i) => {
      let editor = this.editors.get(t.id);
      if (!editor) {
        editor = new RevisionEditor(t.id, onRequest);
        this.editors.set(t.id, editor);
        el.revisionEditors.insertBefore(editor.root, el.revisionEditors.children[i] ?? null);
      }
      editor.render(t.title, editable);
      editor.el.locked.hidden = requestStatus !== "tasking" && requestStatus !== "asking";
    });
    el.revisionEditors.hidden = tasks.length === 0;
    // タスクのページでは、入力欄の見出しが欄の見出しを兼ねる。
    el.reviewHeading.hidden = !onRequest;
    el.review.hidden = tasks.length === 0 && el.revisionList.hidden;
    const revising = tasks.some((t) => draftOf(t.id).text.trim() !== "");
    el.approve.hidden = !(onRequest && reviewing && !revising);
    el.revise.hidden = !(onRequest && reviewing && revising);
    el.approve.disabled = el.revise.disabled = submitting.has(requestID);
  }

  // 文書を次の状態に進める API を呼び、進んだあとの表示にする。失敗したら message と理由を出す。
  // 待っているあいだに別の文書に移っていたら、その表示は変えない。
  async advance(button, path, message, body = {}) {
    const id = this.detail.id;
    const since = draftClock;
    button.disabled = true;
    try {
      const detail = await postAction(this.kind, id, path, body);
      if (this.detail?.id === id) {
        this.generation++;
        this.show(detail, since);
      }
      await loadAll();
    } catch (e) {
      if (this.detail?.id === id) showError(this.el.error, message + ": " + e.message);
    } finally {
      button.disabled = false;
    }
  }

  // 承認待ちの要望を、承認するか修正を始める。先に、保存していない修正指示を保存し終える。保存に失敗したら始めない。
  async submitReview(button, path, message) {
    const id = this.detail.id;
    if (submitting.has(id)) return;
    submitting.add(id);
    this.el.error.hidden = true;
    renderRevisions();
    try {
      const tasks = KINDS.task.items.filter((t) => t.request === id);
      const saved = await Promise.all(tasks.map((t) => saveDraft(draftOf(t.id))));
      // 待っているあいだに別の要望に移っていたら、やめる。保存は済んでいるので、戻ればもう一度押せる。
      if (this.detail?.id !== id) return;
      if (saved.includes(false)) {
        showError(this.el.error, message + ": 修正指示を保存できませんでした");
        return;
      }
      await this.advance(button, path, message);
    } finally {
      submitting.delete(id);
      renderRevisions();
    }
  }

  // 開いている文書をアーカイブする。一緒にアーカイブできる文書があれば、どうするかを先に尋ねる。
  async archive() {
    const id = this.detail.id;
    const button = this.el.archive;
    button.disabled = true;
    this.el.error.hidden = true;
    try {
      // 画面の一覧は古いことがあるので、読み直してから関係する文書を探す。
      // 待っているあいだに別のページに移ったら、やめる。
      const left = () => this.page.hidden || this.detail?.id !== id || document.body.classList.contains("gated");
      const body = await chooseArchive(this.kind, this.detail, { left });
      if (body === null) return;
      await this.advance(button, "/archive", "アーカイブできませんでした", body);
    } catch (e) {
      showError(this.el.error, "アーカイブできませんでした: " + e.message);
    } finally {
      button.disabled = false;
    }
  }

  // 開いている文書を削除する。button は押されたボタン(削除か破棄)。
  async remove(button) {
    const d = this.detail;
    const discarding = button === this.el.discard;
    const verb = discarding ? "破棄" : "削除";
    // 要望を消すとタスクも消える。承認待ちのほか、修正指示のあとの質問中にもタスクがある。
    const hasTasks = this.kind === KINDS.request && (d.status === "review" || KINDS.task.items.some((t) => t.request === d.id));
    const tasks = hasTasks ? "この要望のタスクもすべて削除されます。" : "";
    const message = `${this.kind.noun}「${d.title}」を${verb}します。${tasks}元に戻せません。よろしいですか？`;
    if (discarding ? !(await askDiscard(message)) : !confirm(message)) return;
    button.disabled = true;
    try {
      await api(docURL(this.kind, d.id), { method: "DELETE" });
      go("#/");
    } catch (e) {
      showError(this.el.error, verb + "できませんでした: " + e.message);
    } finally {
      button.disabled = false;
    }
  }
}

// 依存先に、完了していないものがあれば true を返す。
// アーカイブ済みは完了とみなし、一覧に無い依存先も完了とみなす(サーバーの Schedule と同じ)。
function hasUnfinishedDepends(d) {
  return (d.depends || []).some((id) => {
    const s = statusOf(KINDS.task.items, id);
    return s !== undefined && s !== "done" && s !== "archived";
  });
}

// 文書に POST の操作を送り、返ってきた詳細を返す。
function postAction(kind, id, path, body) {
  return api(docURL(kind, id) + path, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
}

// アーカイブの送り先と範囲を決める。やめるときは null、そうでなければ /archive へ送る本文を返す。
// 一緒にアーカイブできる文書があれば askArchive で尋ね、無ければ confirmFirst のときだけ confirm で確認する。
// left は待っているあいだに画面を離れたかを返す関数。離れたらやめる。
async function chooseArchive(kind, d, { left = () => false, confirmFirst = false } = {}) {
  // 画面の一覧は古いことがあるので、読み直してから関係する文書を探す。
  const [requests, tasks] = await Promise.all([api(KINDS.request.api), api(KINDS.task.api)]);
  if (left()) return null;
  const related = findRelated(kind, d, requests, tasks);
  if (related.length === 0) {
    return confirmFirst && !confirm(`${kind.noun}「${d.title}」をアーカイブします。元に戻せません。よろしいですか？`) ? null : {};
  }
  const choice = await askArchive(related);
  if (choice === "" || left()) return null;
  if (choice !== "all") return {};
  return {
    request: related.some(([k]) => k === KINDS.request),
    tasks: related.filter(([k]) => k === KINDS.task).map(([, item]) => item.id),
  };
}

// kind の文書 d と一緒にアーカイブできる文書を、[種類, 一覧の項目] の並びで返す。対象は完了のものだけ。
// 要望ではその要望から作ったタスク、タスクでは元の要望と、同じ要望から作ったほかのタスク。
function findRelated(kind, d, requests, tasks) {
  const requestID = kind === KINDS.request ? d.id : d.request;
  if (!requestID) return [];
  const related = [];
  if (kind === KINDS.task) {
    related.push(...requests.filter((r) => r.id === requestID).map((r) => [KINDS.request, r]));
  }
  // 一覧は新しい順なので、作った順にして並べる。
  related.push(...tasks.filter((t) => t.request === requestID && !(kind === KINDS.task && t.id === d.id))
    .reverse().map((t) => [KINDS.task, t]));
  return related.filter(([, item]) => item.status === "done");
}

// ---- アーカイブの確認 ----

const archiveDialog = document.getElementById("archive-dialog");

// related も一緒にアーカイブするかを尋ねる。答えは、一緒になら "all"、これだけなら "one"、やめるなら ""。
function askArchive(related) {
  document.getElementById("archive-list").replaceChildren(...related.map(([kind, item]) => {
    const li = document.createElement("li");
    li.textContent = kind.noun + ": " + item.title;
    return li;
  }));
  // Esc などで閉じたときは returnValue が変わらないので、開く前に空にする。
  archiveDialog.returnValue = "";
  archiveDialog.showModal();
  return new Promise((resolve) => {
    archiveDialog.addEventListener("close", () => resolve(archiveDialog.returnValue), { once: true });
  });
}

// ---- 破棄の確認 ----

const discardDialog = document.getElementById("discard-dialog");

// 破棄してよいかを尋ねる。破棄するなら true、やめるなら false。
function askDiscard(message) {
  document.getElementById("discard-message").textContent = message;
  // Esc などで閉じたときは returnValue が変わらないので、開く前に空にする。
  discardDialog.returnValue = "";
  discardDialog.showModal();
  return new Promise((resolve) => {
    discardDialog.addEventListener("close", () => resolve(discardDialog.returnValue === "discard"), { once: true });
  });
}

function renderQuestion(q, index, asking) {
  const fs = document.createElement("fieldset");
  fs.dataset.index = index;
  const legend = document.createElement("legend");
  legend.textContent = q.question;
  fs.append(legend);

  if (q.answer) {
    // 回答済みの質問は、選んだ選択肢と自由記述を読むだけ。
    const parts = [];
    if (q.answer.selected?.length) parts.push(["選択", q.answer.selected.join("、")]);
    if (q.answer.text) parts.push(["自由記述", q.answer.text]);
    for (const [label, value] of parts) {
      const p = document.createElement("p");
      p.className = "answer";
      const l = document.createElement("span");
      l.className = "answer-label";
      l.textContent = label + ": ";
      p.append(l, value);
      fs.append(p);
    }
    return fs;
  }
  if (!asking) {
    const p = document.createElement("p");
    p.className = "answer";
    p.textContent = "未回答";
    fs.append(p);
    return fs;
  }

  // 未回答の質問は、選択肢を縦に並べて答える。1つだけ選ぶならラジオボタン、複数ならチェックボックス。
  // 自由記述も選択肢の一つで、選んだときだけ記述が回答になる。
  const type = q.multiple ? "checkbox" : "radio";
  const options = document.createElement("div");
  options.className = "options";
  const makeChoice = (value, text) => {
    const label = document.createElement("label");
    const input = document.createElement("input");
    input.type = type;
    input.name = "q" + index;
    input.value = value;
    label.append(input, text);
    options.append(label);
    return input;
  };
  for (const opt of q.options || []) makeChoice(opt, opt);
  const free = makeChoice("", "自由記述");
  free.className = "answer-free";
  const textarea = document.createElement("textarea");
  textarea.rows = 3;
  textarea.className = "answer-text";
  textarea.setAttribute("aria-label", "自由記述");
  // 記述を書き始めたら、自由記述を選んだことにする。
  textarea.addEventListener("input", () => {
    if (textarea.value.trim() !== "") free.checked = true;
  });
  options.append(textarea);
  if (!q.options?.length) free.checked = true;
  fs.append(options);
  return fs;
}

// 未回答の質問への回答を集める。答えていない質問があればエラーの文を返す。
function collectAnswers(questionList) {
  const answers = {};
  for (const fs of questionList.querySelectorAll("fieldset")) {
    const free = fs.querySelector(".answer-free");
    if (!free) continue; // 回答済み
    const text = fs.querySelector(".answer-text").value;
    const selected = [...fs.querySelectorAll("input:checked")]
      .filter((el) => el !== free)
      .map((el) => el.value);
    if (free.checked && text.trim() === "") {
      return { error: "自由記述を選んだ質問には、記述を書いてください。" };
    }
    if (selected.length === 0 && !free.checked) {
      return { error: "すべての質問に答えてください。" };
    }
    answers[fs.dataset.index] = { selected, text: free.checked ? text : "" };
  }
  return { answers };
}

const requestView = new DetailView(KINDS.request, document.getElementById("page-request"));
const taskView = new DetailView(KINDS.task, document.getElementById("page-task"));

// ---- 添付のポップアップ ----

// Esc キーで閉じるのと、後ろの画面を操作させないのは、モーダルの dialog に任せる。
const viewer = document.getElementById("viewer");
const viewerTitle = document.getElementById("viewer-title");
const viewerContent = document.getElementById("viewer-content");
// 開くたびに増やす。前に開いた添付の読み込みの結果を、開き直したポップアップに入れないようにする。
let viewerGeneration = 0;

// 添付 attachment の中身を url から読んで、ポップアップで見せる。種類は attachment.kind に従う。
async function openViewer(attachment, url) {
  const generation = ++viewerGeneration;
  const fail = (reason) => {
    if (generation !== viewerGeneration) return;
    const p = document.createElement("p");
    p.className = "error";
    p.textContent = "読み込めませんでした" + (reason ? ": " + reason : "");
    viewerContent.replaceChildren(p);
  };
  viewerTitle.textContent = attachment.name;
  viewer.classList.toggle("viewer-text", attachment.kind === "text");
  viewerContent.replaceChildren();
  viewer.showModal();
  viewerContent.scrollTop = 0;
  if (attachment.kind === "image") {
    const img = document.createElement("img");
    img.alt = attachment.name;
    img.addEventListener("error", () => fail());
    img.src = url;
    viewerContent.append(img);
    return;
  }
  try {
    const res = await fetch(url);
    if (!res.ok) throw new Error((await res.text()).trim() || res.statusText);
    const text = decodeText(await res.arrayBuffer(), res.headers.get("Content-Type"));
    if (generation !== viewerGeneration) return;
    // HTML などを解釈させないように、必ず文字として入れる。
    const pre = document.createElement("pre");
    pre.textContent = text;
    viewerContent.replaceChildren(pre);
  } catch (e) {
    fail(e.message);
  }
}

// テキストの添付を文字列にする。サーバーは BOM が無ければ UTF-8 とみなすので、UTF-8 として読めないものは Shift_JIS も試す。
function decodeText(data, contentType) {
  const charset = /charset=([\w-]+)/.exec(contentType)?.[1] ?? "utf-8";
  for (const encoding of charset === "utf-8" ? ["utf-8", "shift_jis"] : [charset]) {
    try {
      return new TextDecoder(encoding, { fatal: true }).decode(data);
    } catch {
      // 次の文字コードを試す。
    }
  }
  return new TextDecoder(charset).decode(data);
}

document.getElementById("viewer-close").addEventListener("click", () => viewer.close());
// 外側(背景)のクリックは dialog 自身が受ける。中で文字を選び始めて外で離したときは閉じない。
let pressedOutside = false;
viewer.addEventListener("pointerdown", (e) => {
  pressedOutside = e.target === viewer;
});
viewer.addEventListener("click", (e) => {
  if (pressedOutside && e.target === viewer) viewer.close();
});
// 閉じたら中身を捨てる。close は遅れて届くので、すぐに開き直していたら何もしない。
viewer.addEventListener("close", () => {
  if (viewer.open) return;
  viewerGeneration++;
  viewerContent.replaceChildren();
});

// ---- 要望の追加・編集のページ ----

// 追加と編集で共用するページ。editingId が null なら追加、ID が入っていればその要望の編集。
const form = document.getElementById("request-form");
const formHeading = document.getElementById("request-form-heading");
const bodyInput = document.getElementById("request-body");
const formError = document.getElementById("request-form-error");
const submitButton = document.getElementById("request-submit");
const cancelLink = document.getElementById("request-cancel");
let editingId = null;
// フォームを開くたびに増やす。前に開いたときの読み込みの結果を、開き直したフォームに入れないようにする。
let formGeneration = 0;

// ---- 要望の対象リポジトリ ----

const formReposMenu = document.getElementById("request-repos-menu");
const formReposList = document.getElementById("request-repos");
const formReposEmpty = document.createElement("p");
formReposEmpty.className = "empty";
formReposEmpty.textContent = "選べる対象リポジトリはまだありません。";
formReposMenu.append(formReposEmpty);
const formRepoChecks = new Map(); // リポジトリの名前からチェックボックスの label を引く
let selectedRepos = new Set();
// 編集している要望に記録済みの対象リポジトリ。一覧より先に読めても、選択を外しても、選択肢に残す。
let savedRepos = [];

// 選択肢を、すべての要望とタスクの対象リポジトリに合わせる。一覧の絞り込みには左右されない。
// メニューを開いたまま読み直してもフォーカスを失わないように、増減した分だけを足し引きする。
function updateFormRepoOptions() {
  const items = Object.values(KINDS).flatMap((kind) => kind.items);
  const repos = [...new Set([...items.flatMap((it) => it.repos || []), ...savedRepos])].sort((a, b) => a.localeCompare(b));
  for (const [repo, label] of formRepoChecks) {
    if (repos.includes(repo)) continue;
    label.remove();
    formRepoChecks.delete(repo);
  }
  repos.forEach((repo, i) => {
    if (formRepoChecks.has(repo)) return;
    const label = document.createElement("label");
    const check = document.createElement("input");
    check.type = "checkbox";
    check.value = repo;
    check.addEventListener("change", () => {
      if (check.checked) selectedRepos.add(repo);
      else selectedRepos.delete(repo);
      renderFormRepos();
    });
    const name = document.createElement("span");
    name.className = "menu-repo";
    name.textContent = repo;
    label.append(check, name);
    formRepoChecks.set(repo, label);
    formReposMenu.insertBefore(label, formReposMenu.children[i] ?? null);
  });
  formReposEmpty.hidden = repos.length > 0;
  renderFormRepos();
}

// 選んでいる対象リポジトリを、チェックボックスと名前の並びに反映する。
function renderFormRepos() {
  for (const [repo, label] of formRepoChecks) label.querySelector("input").checked = selectedRepos.has(repo);
  formReposList.replaceChildren(...[...formRepoChecks.keys()]
    .filter((repo) => selectedRepos.has(repo))
    .sort((a, b) => a.localeCompare(b))
    .map((repo) => {
      const li = document.createElement("li");
      li.textContent = repo;
      return li;
    }));
}

// 対象リポジトリの選択を repos にする。
function setFormRepos(repos) {
  savedRepos = repos;
  selectedRepos = new Set(repos);
  updateFormRepoOptions();
}

// ---- 要望の添付 ----

const attachmentArea = document.getElementById("request-attachments");
const attachmentList = document.getElementById("request-attachment-list");
const attachButton = document.getElementById("request-attach");
const fileInput = document.getElementById("request-files");
// フォームに並べている添付。これから送るものは file を、保存済みのものは id を持つ。
let attachments = [];
// 保存するときに消す、保存済みの添付の ID。
let removedIds = [];

function makeIcon(name) {
  const icon = document.createElement("i");
  icon.className = "ti " + name;
  icon.setAttribute("aria-hidden", "true");
  return icon;
}

// 要望 id の添付 attachment の中身を返す URL。
function attachmentURL(id, attachment) {
  return docURL(KINDS.request, id) + "/attachments/" + encodeURIComponent(attachment);
}

// 添付1件のアイコンの枠を作る。画像はサムネイル、ほかはファイルのアイコンにする。
// 画像とテキストは、枠を押すと url の中身をポップアップで見られるボタンにする。url はほかの種類なら使わない。
function makePreview(attachment, url) {
  const openable = attachment.kind === "image" || attachment.kind === "text";
  const preview = document.createElement(openable ? "button" : "div");
  preview.className = "attachment-preview";
  if (openable) {
    preview.type = "button";
    preview.setAttribute("aria-label", attachment.name + " を表示");
    preview.addEventListener("click", () => openViewer(attachment, url));
  }
  if (attachment.kind === "image") {
    const img = document.createElement("img");
    img.alt = "";
    // ブラウザが描けない画像は、ファイルのアイコンにする。
    img.addEventListener("error", () => img.replaceWith(makeIcon("ti-file")));
    img.src = url;
    preview.append(img);
  } else {
    preview.append(makeIcon("ti-file"));
  }
  return preview;
}

// 添付1件の、アイコンとファイル名の表示を作る。
function makeAttachmentCard(attachment, url) {
  const li = document.createElement("li");
  li.className = "attachment";
  li.title = attachment.name;
  const label = document.createElement("span");
  label.className = "attachment-name";
  label.textContent = attachment.name;
  li.append(makePreview(attachment, url), label);
  return li;
}

// フォームに並べる添付1件の表示を作り、entry に持たせる。アイコンの右上に削除のボタンを置く。
function makeAttachment(entry, attachment, url) {
  const li = makeAttachmentCard(attachment, url);
  const remove = document.createElement("button");
  remove.type = "button";
  remove.className = "attachment-remove";
  remove.title = "削除";
  remove.setAttribute("aria-label", attachment.name + " を削除");
  remove.append(makeIcon("ti-x"));
  remove.addEventListener("click", () => removeAttachment(entry));
  // ボタンは入れ子にできないので、枠の次に置いて CSS で重ねる。
  li.firstChild.after(remove);
  entry.element = li;
  return entry;
}

// まだ送っていないファイルの種類と Content-Type を、保存した後と同じになるように、サーバー
// (internal/docs/attachment.go の describe が使う http.DetectContentType)に合わせて先頭の中身から決める。
async function detectType(file) {
  const head = new Uint8Array(await file.slice(0, 512).arrayBuffer());
  const text = String.fromCharCode(...head); // 1バイトを1文字にして、先頭の並びを比べる。
  const image = [
    [/^\x89PNG\r\n\x1a\n/, "image/png"],
    [/^\xff\xd8\xff/, "image/jpeg"],
    [/^GIF8[79]a/, "image/gif"],
    [/^RIFF[^]{4}WEBPVP/, "image/webp"],
    [/^BM/, "image/bmp"],
    [/^\x00\x00[\x01\x02]\x00/, "image/x-icon"],
  ].find(([pattern]) => pattern.test(text));
  if (image) return { kind: "image", contentType: image[1] };
  // PDF と PostScript は、文字だけで始まっていてもテキストにしない。
  if (/^%(PDF-|!PS-Adobe-)/.test(text)) return { kind: "other" };
  const bom = [[/^\xfe\xff/, "utf-16be"], [/^\xff\xfe/, "utf-16le"]].find(([pattern]) => pattern.test(text));
  if (bom) return { kind: "text", contentType: "text/plain;charset=" + bom[1] };
  // テキストに現れない制御文字があれば、バイナリとみなす。
  if (/[\x00-\x08\x0b\x0e-\x1a\x1c-\x1f]/.test(text)) return { kind: "other" };
  return { kind: "text", contentType: "text/plain;charset=utf-8" };
}

function addFiles(files) {
  for (const file of files) {
    // 中身を読み終える前に送っても漏れないように、先にファイルのアイコンで並べる。
    const entry = makeAttachment({ file }, { name: file.name, kind: "other" });
    attachments.push(entry);
    attachmentList.append(entry.element);
    showFilePreview(entry);
  }
}

// 未送信のファイル entry が画像かテキストなら、枠を中身を見られるものに替える。
async function showFilePreview(entry) {
  const { file } = entry;
  let type;
  try {
    type = await detectType(file);
  } catch {
    return; // 読めないファイルは、ファイルのアイコンのままにする。
  }
  // 読んでいる間に削除されていたら、URL を作らない。
  if (type.kind === "other" || !attachments.includes(entry)) return;
  // 判定した Content-Type で読めるように、型を付け直す。
  entry.url = URL.createObjectURL(file.slice(0, file.size, type.contentType));
  const preview = makePreview({ name: file.name, kind: type.kind }, entry.url);
  entry.element.querySelector(".attachment-preview").replaceWith(preview);
}

// 要望 request の保存済みの添付を、先に選んだファイルより前に並べる。
function showSavedAttachments(request) {
  const saved = (request.attachments || []).map((a) => makeAttachment({ id: a.id }, a, attachmentURL(request.id, a.id)));
  attachments.unshift(...saved);
  attachmentList.prepend(...saved.map((entry) => entry.element));
}

function removeAttachment(entry) {
  const index = attachments.indexOf(entry);
  attachments.splice(index, 1);
  if (entry.id) removedIds.push(entry.id);
  if (entry.url) URL.revokeObjectURL(entry.url);
  entry.element.remove();
  // キーボードで続けて操作できるように、隣の削除ボタンにフォーカスを移す。
  const next = attachments[index] ?? attachments[index - 1];
  (next?.element.querySelector(".attachment-remove") ?? attachButton).focus();
}

function clearAttachments() {
  for (const entry of attachments) {
    if (entry.url) URL.revokeObjectURL(entry.url);
  }
  attachments = [];
  removedIds = [];
  attachmentList.replaceChildren();
}

attachButton.addEventListener("click", () => fileInput.click());
fileInput.addEventListener("change", () => {
  addFiles(fileInput.files);
  fileInput.value = ""; // 同じファイルを選び直しても change が起きるようにする。
});
// paste の宛先はフォーカスのある要素になるとは限らないので、document で受けてフォーカスの位置を確かめる。
// 内容の欄などへの貼り付けには手を出さない。
document.addEventListener("paste", (e) => {
  if (!attachmentArea.contains(document.activeElement)) return;
  const files = e.clipboardData.files;
  if (files.length === 0) return;
  e.preventDefault();
  addFiles(files);
});

// ---- 要望の追加・編集の表示と送信 ----

// id を渡すとその要望の編集、省くと新規追加として表示する。
async function showForm(id, repo) {
  const generation = ++formGeneration;
  form.reset();
  clearAttachments();
  setFormRepos(!id && repo ? [repo] : []);
  formError.hidden = true;
  editingId = id ?? null;
  setHeading(formHeading, KINDS.request, id ? "要望を編集" : "要望を追加");
  submitButton.textContent = id ? "保存" : "追加";
  submitButton.disabled = false;
  // キャンセルしたら、編集なら要望のページに、追加なら一覧に戻る。
  cancelLink.href = id ? pageHash(KINDS.request, id) : "#/";
  if (id) {
    try {
      const request = await api(docURL(KINDS.request, id));
      if (generation !== formGeneration) return;
      showSavedAttachments(request);
      bodyInput.value = request.body;
      setFormRepos(request.repos || []);
      if (!isEditable(request.status)) {
        submitButton.disabled = true;
        showError(formError, "未着手か失敗した要望だけ編集できます。");
      }
    } catch (e) {
      if (generation !== formGeneration) return;
      submitButton.disabled = true;
      showError(formError, "要望を開けませんでした: " + e.message);
    }
  }
  bodyInput.focus();
}

form.addEventListener("submit", async (e) => {
  e.preventDefault();
  // 名前は入力させず、サーバーが内容から作る。編集したときも内容から作り直す。
  if (bodyInput.value.trim() === "") {
    showError(formError, "内容を入力してください。");
    bodyInput.focus();
    return;
  }
  const id = editingId;
  const hash = location.hash;
  submitButton.disabled = true;
  // サーバーが Claude に名前を付けさせるので、数秒かかることがある。
  submitButton.textContent = id ? "保存中…" : "追加中…";
  const data = new FormData();
  data.append("body", bodyInput.value);
  for (const repo of selectedRepos) data.append("repos", repo);
  for (const removed of removedIds) data.append("remove", removed);
  for (const { file } of attachments) {
    if (file) data.append("files", file);
  }
  try {
    const saved = await api(id ? docURL(KINDS.request, id) : KINDS.request.api, {
      method: id ? "PUT" : "POST",
      body: data,
    });
    // 待っているあいだに別のページに移っていたら、そのページのまま一覧だけを読み直す。
    if (location.hash !== hash) {
      await loadAll();
      return;
    }
    // 編集したら、保存した内容を要望のページで見せる。追加したら一覧に戻る。
    go(id ? pageHash(KINDS.request, saved.id) : "#/");
  } catch (err) {
    showError(formError, (id ? "保存" : "追加") + "できませんでした: " + err.message);
    submitButton.disabled = false;
    submitButton.textContent = id ? "保存" : "追加";
  }
});

// ---- 使用量 ----

// 使用量を読み直す間隔(ミリ秒)。サーバーがまだ取れていないあいだは短くする。
const USAGE_INTERVAL = 30000;
const USAGE_PENDING_INTERVAL = 2000;

// 取得中として出す理由。期限切れは Claude Code がトークンを更新すれば取れ、更新できなければログインの案内が出るので、エラーにしない。
const USAGE_PENDING = ["pending", "expired"];

// 上限ごとの、期間の長さ(ミリ秒)とリセット時期の文言。時刻は閲覧している端末のもの。
const USAGE_LIMITS = {
  fiveHour: { period: 5 * 60 * 60 * 1000, resetText: (d) => clockText(d) + "にリセットされます" },
  sevenDay: { period: 7 * 24 * 60 * 60 * 1000, resetText: (d) => clockText(d) + " (" + "日月火水木金土"[d.getDay()] + ")にリセット" },
};

// 使用割合が無い理由の表示。
const USAGE_ERRORS = {
  pending: "取得中です",
  no_credentials: "ログイン情報がありません",
  expired: "取得中です",
  failed: "取得できません",
  unexpected_response: "応答を読み取れません",
};

const usageButton = document.getElementById("usage-button");
const usagePopup = document.getElementById("usage-popup");

// 最後に読んだ GET /api/usage の結果。
let usage = { fiveHour: { error: "pending" }, sevenDay: { error: "pending" } };

function clockText(date) {
  return date.getHours() + ":" + String(date.getMinutes()).padStart(2, "0");
}

// 使用割合の色を決めるクラス。
function usageLevel(percent) {
  if (percent >= 90) return "danger";
  return percent >= 75 ? "warn" : "normal";
}

// 画面に出す使用割合。表示の数字と色の境目が食い違わないように、切り捨てる。無ければ null。
function usedPercent(limit) {
  return typeof limit.usedPercent === "number" ? Math.floor(limit.usedPercent) : null;
}

function setLevel(el, percent) {
  el.classList.remove("normal", "warn", "danger");
  if (percent !== null) el.classList.add(usageLevel(percent));
}

function renderUsage() {
  // 円メーターは、取得できた上限のうち使用割合が高いほうを示す。
  const percents = Object.keys(USAGE_LIMITS).map((key) => usedPercent(usage[key])).filter((p) => p !== null);
  const highest = percents.length > 0 ? Math.max(...percents) : null;
  const pending = highest === null && Object.keys(USAGE_LIMITS).every((key) => USAGE_PENDING.includes(usage[key].error));
  setLevel(usageButton, highest);
  usageButton.classList.toggle("unavailable", highest === null);
  usageButton.classList.toggle("failed", highest === null && !pending);
  const label = "使用量(" + (highest !== null ? highest + "%" : pending ? "取得中" : "取得できません") + ")";
  usageButton.setAttribute("aria-label", label);
  usageButton.title = label;
  const clamp = (p) => Math.min(Math.max(p, 0), 100);
  document.getElementById("usage-meter-arc").setAttribute("stroke-dasharray", clamp(highest ?? 0) + " 100");

  for (const [key, { period, resetText }] of Object.entries(USAGE_LIMITS)) {
    const limit = usage[key];
    const row = usagePopup.querySelector('[data-limit="' + key + '"]');
    const percent = usedPercent(limit);
    // リセット日時は、秒の端数で1分前の時刻にならないように、分に丸める。
    const resetsAt = percent !== null && limit.resetsAt ? new Date(Math.round(Date.parse(limit.resetsAt) / 60000) * 60000) : null;
    setLevel(row, percent);
    row.querySelector(".usage-reset").textContent =
      percent === null ? USAGE_ERRORS[limit.error] ?? "取得できません" : resetsAt ? resetText(resetsAt) : "";
    row.querySelector(".usage-percent").textContent = percent === null ? "--%" : percent + "%";
    row.querySelector(".usage-fill").style.width = clamp(percent ?? 0) + "%";
    // 期間の始まりから今までの経過時間の割合。リセット日時が無ければ出さない。
    const ideal = row.querySelector(".usage-ideal");
    ideal.hidden = !resetsAt;
    if (resetsAt) {
      const elapsed = clamp((Date.now() - (resetsAt.getTime() - period)) / period * 100);
      ideal.style.left = elapsed + "%";
      ideal.style.transform = "translateX(-" + elapsed + "%)";
    }
  }
}

// 使用量を読み直して表示し、次の読み直しを予約する。どのページでも更新するので、一覧の読み直しとは別に回す。
async function loadUsage() {
  try {
    usage = await api("/api/usage");
  } catch {
    usage = { fiveHour: { error: "failed" }, sevenDay: { error: "failed" } };
  }
  renderUsage();
  const pending = USAGE_PENDING.includes(usage.fiveHour.error);
  setTimeout(loadUsage, pending ? USAGE_PENDING_INTERVAL : USAGE_INTERVAL);
}

// 開くときに描き直して、現在時刻の位置を合わせる。
usagePopup.addEventListener("beforetoggle", renderUsage);

// ---- ページの切り替え ----

// URL の # の後ろとページの対応。当てはまらなければ一覧に戻す。
const ROUTES = [
  [/^#\/requests\/new(?:\?repo=([^&]*))?$/, "page-request-form", (repo) => showForm(undefined, repo)],
  [/^#\/requests\/([^/]+)\/edit$/, "page-request-form", (id) => showForm(id)],
  [/^#\/requests\/([^/]+)$/, "page-request", (id) => showDetail(requestView, id)],
  [/^#\/tasks\/([^/]+)$/, "page-task", (id) => showDetail(taskView, id)],
  [/^(#\/?)?$/, "page-list", () => {}],
];

async function showDetail(view, id) {
  try {
    await view.load(id);
  } catch (e) {
    view.showLoadError(e.message);
  }
}

// 最後に表示したページの URL の # の後ろ。
let routedHash = null;

async function route() {
  saveAllDrafts();
  // 案内を出しているあいだは、書きかけのフォームを捨てないようにページを切り替えない。案内を閉じるときに合わせる。
  if (document.body.classList.contains("gated")) return;
  routedHash = location.hash;
  for (const [pattern, page, show] of ROUTES) {
    const m = location.hash.match(pattern);
    if (!m) continue;
    for (const p of document.querySelectorAll(".page")) p.hidden = p.id !== page;
    formReposMenu.hidePopover(); // 開いたままページを移っても、残らないようにする。
    viewer.close(); // ブラウザの「戻る」などでページを移ったら、ポップアップも閉じる。
    archiveDialog.close();
    usagePopup.hidePopover();
    // フォームを離れたら添付を捨てて、サムネイルの object URL を解放する。
    if (page !== "page-request-form") {
      formGeneration++;
      clearAttachments();
    }
    window.scrollTo(0, 0);
    await show(...m.slice(1).map((v) => v === undefined ? v : decodeURIComponent(v)));
    await loadAll();
    return;
  }
  go("#/");
}

// ---- ログイン ----

// ログインの状態を確かめる間隔(ミリ秒)。普段、案内を出しているあいだ、ブラウザでの認証を待つあいだ。
const LOGIN_INTERVAL = 30000;
const LOGIN_REQUIRED_INTERVAL = 5000;
const LOGIN_WAITING_INTERVAL = 1000;

// 案内を出す状態の文言。
const LOGIN_MESSAGES = {
  required: "Claude Code へのログインが必要です。",
  waiting: "ブラウザでログインしてください。",
  failed: "ログインできませんでした。もう一度お試しください。",
};

const loginMessage = document.getElementById("login-message");
const loginButton = document.getElementById("login-button");
let loginState = null; // 案内に出している状態。まだ出していなければ null
let loginTimer = null;
// 問い合わせるたびに増やす。先に始めた確認の結果で、あとの操作の結果を上書きしないようにする。
let loginGeneration = 0;
let started = false; // 普段の画面を1度でも出したか
let beforeGate = null; // 案内に切り替える前のフォーカスとスクロールの位置

// ログインの状態を読み(method が POST なら始め、DELETE ならやめ)、画面に反映して次の確認を予約する。
async function checkLogin(method = "GET") {
  clearTimeout(loginTimer);
  const generation = ++loginGeneration;
  let state = "unknown";
  try {
    state = (await api("/api/login", { method })).state;
  } catch {
    // 確認できなかったときと同じに扱う。
  }
  if (generation !== loginGeneration) return;
  if (state in LOGIN_MESSAGES) {
    showLogin(state);
  } else if (state === "ok" || !started && loginState === null) {
    // 起動時に確認できなかったら、ログイン済みかもしれないので、普段の画面を使わせる。
    hideLogin();
  } // ほかで確認できなかったときは、今の画面のままにする。
  const gated = document.body.classList.contains("gated");
  const interval = !gated ? LOGIN_INTERVAL : loginState === "waiting" ? LOGIN_WAITING_INTERVAL : LOGIN_REQUIRED_INTERVAL;
  loginTimer = setTimeout(checkLogin, interval);
}

function showLogin(state) {
  if (!document.body.classList.contains("gated")) {
    // モーダルを開いたままだと、案内のボタンを押せない。
    viewer.close();
    archiveDialog.close();
    for (const popup of document.querySelectorAll("[popover]")) popup.hidePopover();
    beforeGate = { focused: document.activeElement, scrollY: window.scrollY };
    document.body.classList.add("gated");
  }
  if (state === loginState) return;
  loginState = state;
  loginMessage.textContent = LOGIN_MESSAGES[state];
  loginMessage.className = state === "failed" ? "error" : "";
  loginButton.textContent = state === "waiting" ? "キャンセル" : "ログイン";
  loginButton.classList.toggle("primary", state !== "waiting");
  loginButton.hidden = false;
}

// 普段の画面を出す。案内に切り替える前のページのままなら、入力中の内容を残す。
function hideLogin() {
  if (!document.body.classList.contains("gated")) return;
  document.body.classList.remove("gated");
  loginState = null;
  if (!started) {
    started = true;
    loadPlay();
    loadUsage();
  }
  if (location.hash !== routedHash) {
    route();
    return;
  }
  beforeGate?.focused?.focus({ preventScroll: true });
  window.scrollTo(0, beforeGate?.scrollY ?? 0);
  loadAll();
}

loginButton.addEventListener("click", async () => {
  loginButton.disabled = true;
  await checkLogin(loginState === "waiting" ? "DELETE" : "POST");
  loginButton.disabled = false;
});

window.addEventListener("hashchange", route);
Object.values(KINDS).forEach(setupFilter);
// 保存した状態を戻してから、最初の一覧を描く。
loadUIState().finally(() => {
  Object.values(KINDS).forEach(renderFilter);
  checkLogin();
});

// リポジトリフィルタの「すべて」「クリア」。メニューは閉じない。
function setAllRepos(selected) {
  repoFilter.hidden = selected ? new Set() : new Set(repoFilter.repos);
  renderRepoFilter();
  for (const kind of Object.values(KINDS)) renderList(kind);
  saveUIState();
}
document.getElementById("repo-filter-all").addEventListener("click", () => setAllRepos(true));
document.getElementById("repo-filter-clear").addEventListener("click", () => setAllRepos(false));
