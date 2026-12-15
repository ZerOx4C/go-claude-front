"use strict";

// 文書の status の値を画面の表示名にする。知らない値はそのまま出す。
const STATUS_LABELS = { open: "未着手", tasking: "タスク化中", tasked: "タスク化済", working: "作業中", done: "完了" };

// タスク化中の要望か作業中のタスクがあるあいだ、一覧を読み直す間隔(ミリ秒)。
const POLL_INTERVAL = 1000;

// 一覧の種類ごとの設定。要望は編集でき、タスクは編集できない。どちらも未着手なら削除できる。
const KINDS = {
  request: { api: "/api/requests", noun: "要望", editable: true },
  task: { api: "/api/tasks", noun: "タスク", editable: false },
};
for (const [key, kind] of Object.entries(KINDS)) {
  kind.key = key;
  kind.list = document.getElementById(key + "-list");
  kind.empty = document.getElementById(key + "-empty");
  kind.error = document.getElementById(key + "-error");
  kind.items = [];
}

// 追加と編集で共用するダイアログ。editingId が null なら追加、ID が入っていればその要望の編集。
const formDialog = document.getElementById("request-dialog");
const form = document.getElementById("request-form");
const formHeading = document.getElementById("request-form-heading");
const titleInput = document.getElementById("request-title");
const bodyInput = document.getElementById("request-body");
const formError = document.getElementById("request-form-error");
const submitButton = document.getElementById("request-submit");
let editingId = null;

// 要望とタスクで共用する詳細ダイアログ。
const detailDialog = document.getElementById("detail-dialog");
const detailTitle = document.getElementById("detail-title");
const detailStatus = document.getElementById("detail-status");
const detailCreated = document.getElementById("detail-created");
const detailRequest = document.getElementById("detail-request");
const detailBody = document.getElementById("detail-body");
const detailError = document.getElementById("detail-error");
const detailEdit = document.getElementById("detail-edit");
const detailDelete = document.getElementById("detail-delete");
let detail = null; // 詳細ダイアログに出している文書
let detailKind = null; // その種類(KINDS の値)

// fetch して、失敗ならサーバーの返した文言で例外にする。
async function api(url, options) {
  const res = await fetch(url, options);
  if (!res.ok) throw new Error((await res.text()).trim() || res.statusText);
  return res.status === 204 ? null : res.json();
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
}

async function loadList(kind) {
  try {
    kind.items = await api(kind.api);
    renderList(kind);
    kind.error.hidden = true;
  } catch (e) {
    showError(kind.error, kind.noun + "を読み込めませんでした: " + e.message);
  }
}

function renderList(kind) {
  kind.list.replaceChildren(...kind.items.map((it) => {
    const li = document.createElement("li");
    const button = document.createElement("button");
    button.type = "button";
    const title = document.createElement("span");
    title.className = "doc-title";
    title.textContent = it.title;
    const status = document.createElement("span");
    applyStatus(status, it.status);
    button.append(title, status);
    button.addEventListener("click", () => openDetail(kind, it.id));
    li.append(button);
    return li;
  }));
  kind.empty.hidden = kind.items.length > 0;
}

// ---- 詳細ダイアログ ----

async function openDetail(kind, id) {
  try {
    detail = await api(docURL(kind, id));
  } catch (e) {
    showError(kind.error, kind.noun + "を開けませんでした: " + e.message);
    return;
  }
  detailKind = kind;
  detailTitle.textContent = detail.title;
  applyStatus(detailStatus, detail.status);
  detailCreated.textContent = detail.created ? "作成 " + detail.created : "";
  const req = detail.request && KINDS.request.items.find((r) => r.id === detail.request);
  detailRequest.textContent = detail.request ? "元の要望: " + (req ? req.title : detail.request) : "";
  detailBody.textContent = detail.body;
  detailError.hidden = true;
  // 編集と削除は未着手のものだけ。タスク化を始めたあとに要望を書き換えると、タスクと食い違うため。
  const open = detail.status === "open";
  detailEdit.hidden = !(open && kind.editable);
  detailDelete.hidden = !open;
  detailDialog.showModal();
}

document.getElementById("detail-close").addEventListener("click", () => detailDialog.close());

detailEdit.addEventListener("click", () => {
  detailDialog.close();
  openForm(detail);
});

detailDelete.addEventListener("click", async () => {
  if (!confirm(`${detailKind.noun}「${detail.title}」を削除します。元に戻せません。よろしいですか？`)) return;
  detailDelete.disabled = true;
  try {
    await api(docURL(detailKind, detail.id), { method: "DELETE" });
    detailDialog.close();
    await loadAll();
  } catch (e) {
    showError(detailError, "削除できませんでした: " + e.message);
  } finally {
    detailDelete.disabled = false;
  }
});

// ---- 追加・編集ダイアログ ----

// request を渡すとその要望の編集、省くと新規追加として開く。
function openForm(request) {
  form.reset();
  formError.hidden = true;
  editingId = request ? request.id : null;
  formHeading.textContent = request ? "要望を編集" : "要望を追加";
  submitButton.textContent = request ? "保存" : "追加";
  if (request) {
    titleInput.value = request.title;
    bodyInput.value = request.body;
  }
  formDialog.showModal();
  titleInput.focus();
}

document.getElementById("request-add").addEventListener("click", () => openForm());
document.getElementById("request-cancel").addEventListener("click", () => formDialog.close());

form.addEventListener("submit", async (e) => {
  e.preventDefault();
  if (titleInput.value.trim() === "") {
    showError(formError, "名前を入力してください。");
    titleInput.focus();
    return;
  }
  const id = editingId;
  submitButton.disabled = true;
  try {
    const saved = await api(id ? docURL(KINDS.request, id) : KINDS.request.api, {
      method: id ? "PUT" : "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ title: titleInput.value, body: bodyInput.value }),
    });
    formDialog.close();
    await loadAll();
    if (id) openDetail(KINDS.request, saved.id); // 編集したら、保存した内容を詳細ダイアログで見せる
  } catch (err) {
    showError(formError, (id ? "保存" : "追加") + "できませんでした: " + err.message);
  } finally {
    submitButton.disabled = false;
  }
});

// ダイアログの外側(背景)のクリックで閉じる。
for (const d of [formDialog, detailDialog]) {
  d.addEventListener("click", (e) => {
    if (e.target === d) d.close();
  });
}

loadAll();
