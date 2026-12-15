"use strict";

// 文書の status の値を画面の表示名にする。知らない値はそのまま出す。
const STATUS_LABELS = { open: "未着手", tasked: "タスク化済み", done: "完了" };

const list = document.getElementById("request-list");
const empty = document.getElementById("request-empty");
const listError = document.getElementById("request-error");
const dialog = document.getElementById("request-dialog");
const form = document.getElementById("request-form");
const titleInput = document.getElementById("request-title");
const bodyInput = document.getElementById("request-body");
const formError = document.getElementById("request-form-error");
const submitButton = document.getElementById("request-submit");

async function loadRequests() {
  try {
    const res = await fetch("/api/requests");
    if (!res.ok) throw new Error(await res.text());
    renderRequests(await res.json());
    listError.hidden = true;
  } catch (e) {
    listError.textContent = "要望を読み込めませんでした: " + e.message;
    listError.hidden = false;
  }
}

function renderRequests(requests) {
  list.replaceChildren(...requests.map((r) => {
    const li = document.createElement("li");
    const title = document.createElement("span");
    title.className = "request-title";
    title.textContent = r.title;
    const status = document.createElement("span");
    status.className = "status status-" + r.status;
    status.textContent = STATUS_LABELS[r.status] ?? (r.status || "不明");
    li.append(title, status);
    return li;
  }));
  empty.hidden = requests.length > 0;
}

document.getElementById("request-add").addEventListener("click", () => {
  form.reset();
  formError.hidden = true;
  dialog.showModal();
  titleInput.focus();
});

document.getElementById("request-cancel").addEventListener("click", () => dialog.close());

// ダイアログの外側(背景)のクリックで閉じる。
dialog.addEventListener("click", (e) => {
  if (e.target === dialog) dialog.close();
});

form.addEventListener("submit", async (e) => {
  e.preventDefault();
  if (titleInput.value.trim() === "") {
    formError.textContent = "名前を入力してください。";
    formError.hidden = false;
    titleInput.focus();
    return;
  }
  submitButton.disabled = true;
  try {
    const res = await fetch("/api/requests", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ title: titleInput.value, body: bodyInput.value }),
    });
    if (!res.ok) throw new Error(await res.text());
    dialog.close();
    await loadRequests();
  } catch (err) {
    formError.textContent = "追加できませんでした: " + err.message;
    formError.hidden = false;
  } finally {
    submitButton.disabled = false;
  }
});

loadRequests();
