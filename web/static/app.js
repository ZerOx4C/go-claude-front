"use strict";

// 文書の status の値を画面の表示名にする。知らない値はそのまま出す。
const STATUS_LABELS = { open: "未着手", tasked: "タスク化済み", done: "完了" };

const list = document.getElementById("request-list");
const empty = document.getElementById("request-empty");
const listError = document.getElementById("request-error");

// 追加と編集で共用するダイアログ。editingId が null なら追加、ID が入っていればその要望の編集。
const formDialog = document.getElementById("request-dialog");
const form = document.getElementById("request-form");
const formHeading = document.getElementById("request-form-heading");
const titleInput = document.getElementById("request-title");
const bodyInput = document.getElementById("request-body");
const formError = document.getElementById("request-form-error");
const submitButton = document.getElementById("request-submit");
let editingId = null;

const detailDialog = document.getElementById("detail-dialog");
const detailTitle = document.getElementById("detail-title");
const detailStatus = document.getElementById("detail-status");
const detailCreated = document.getElementById("detail-created");
const detailBody = document.getElementById("detail-body");
const detailError = document.getElementById("detail-error");
const detailEdit = document.getElementById("detail-edit");
const detailDelete = document.getElementById("detail-delete");
let detail = null; // 詳細ダイアログに出している要望

// fetch して、失敗ならサーバーの返した文言で例外にする。
async function api(url, options) {
  const res = await fetch(url, options);
  if (!res.ok) throw new Error((await res.text()).trim() || res.statusText);
  return res.status === 204 ? null : res.json();
}

function statusLabel(status) {
  return STATUS_LABELS[status] ?? (status || "不明");
}

function applyStatus(el, status) {
  el.className = "status status-" + status;
  el.textContent = statusLabel(status);
}

function showError(el, message) {
  el.textContent = message;
  el.hidden = false;
}

async function loadRequests() {
  try {
    renderRequests(await api("/api/requests"));
    listError.hidden = true;
  } catch (e) {
    showError(listError, "要望を読み込めませんでした: " + e.message);
  }
}

function renderRequests(requests) {
  list.replaceChildren(...requests.map((r) => {
    const li = document.createElement("li");
    const button = document.createElement("button");
    button.type = "button";
    const title = document.createElement("span");
    title.className = "request-title";
    title.textContent = r.title;
    const status = document.createElement("span");
    applyStatus(status, r.status);
    button.append(title, status);
    button.addEventListener("click", () => openDetail(r.id));
    li.append(button);
    return li;
  }));
  empty.hidden = requests.length > 0;
}

// ---- 詳細ダイアログ ----

async function openDetail(id) {
  try {
    detail = await api("/api/requests/" + encodeURIComponent(id));
  } catch (e) {
    showError(listError, "要望を開けませんでした: " + e.message);
    return;
  }
  detailTitle.textContent = detail.title;
  applyStatus(detailStatus, detail.status);
  detailCreated.textContent = detail.created ? "作成 " + detail.created : "";
  detailBody.textContent = detail.body;
  detailError.hidden = true;
  // 編集と削除は未着手の要望だけ。タスク化したあとに書き換えると、タスクと食い違うため。
  const editable = detail.status === "open";
  detailEdit.hidden = !editable;
  detailDelete.hidden = !editable;
  detailDialog.showModal();
}

document.getElementById("detail-close").addEventListener("click", () => detailDialog.close());

detailEdit.addEventListener("click", () => {
  detailDialog.close();
  openForm(detail);
});

detailDelete.addEventListener("click", async () => {
  if (!confirm(`「${detail.title}」を削除します。元に戻せません。よろしいですか？`)) return;
  detailDelete.disabled = true;
  try {
    await api("/api/requests/" + encodeURIComponent(detail.id), { method: "DELETE" });
    detailDialog.close();
    await loadRequests();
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
    const saved = await api(id ? "/api/requests/" + encodeURIComponent(id) : "/api/requests", {
      method: id ? "PUT" : "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ title: titleInput.value, body: bodyInput.value }),
    });
    formDialog.close();
    await loadRequests();
    if (id) openDetail(saved.id); // 編集したら、保存した内容を詳細ダイアログで見せる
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

loadRequests();
