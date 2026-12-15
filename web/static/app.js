"use strict";

// 文書の status の値を画面の表示名にする。知らない値はそのまま出す。
const STATUS_LABELS = { open: "未着手", tasking: "タスク化中", tasked: "タスク化済", working: "作業中", asking: "質問中", done: "完了" };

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

function go(hash) {
  location.hash = hash;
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
    if (!view.detail || !view.visible()) continue;
    const item = view.kind.items.find((it) => it.id === view.detail.id);
    if (item && item.status !== view.detail.status) view.reload();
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
    // 要望はダイアログで、タスクはページで開く。
    button.addEventListener("click", () => {
      if (kind === KINDS.task) go("#/tasks/" + encodeURIComponent(it.id));
      else requestView.open(it.id);
    });
    li.append(button);
    return li;
  }));
  kind.empty.hidden = kind.items.length > 0;
}

// ---- 詳細 ----

// 詳細の表示。要望のダイアログとタスクのページで共用する。
// close は閉じるとき、deleted は削除したあと、answered は回答したあとに呼ぶ。
class DetailView {
  constructor(kind, root, { visible, close, deleted, answered }) {
    this.kind = kind;
    this.detail = null;
    this.visible = visible;
    this.onDeleted = deleted;
    this.onAnswered = answered;
    root.append(document.getElementById("detail-template").content.cloneNode(true));
    const $ = (cls) => root.querySelector("." + cls);
    this.el = {
      title: $("detail-title"), status: $("detail-status"), created: $("detail-created"),
      request: $("detail-request"), body: $("detail-body"), error: $("detail-error"),
      edit: $("detail-edit"), del: $("detail-delete"), close: $("detail-close"),
      questions: $("questions"), questionList: $("question-list"), answerError: $("answer-error"),
      answerActions: $("answer-actions"), answerButton: $("answer-button"),
    };
    this.el.close.addEventListener("click", close);
    this.el.edit.addEventListener("click", () => go("#/requests/" + encodeURIComponent(this.detail.id) + "/edit"));
    this.el.del.addEventListener("click", () => this.remove());
    this.el.questions.addEventListener("submit", (e) => {
      e.preventDefault();
      this.answer();
    });
  }

  // id の文書を読んで表示する。読めなければ例外にする。
  async load(id) {
    this.detail = await api(docURL(this.kind, id));
    this.render();
  }

  // 文書を読めなかったときに、前の表示を消して理由だけを出す。
  showLoadError(message) {
    this.detail = null;
    const el = this.el;
    el.title.textContent = this.kind.noun + "を開けませんでした";
    el.status.hidden = true;
    for (const e of [el.created, el.request, el.body]) e.textContent = "";
    el.body.hidden = true;
    el.questions.hidden = true;
    el.edit.hidden = true;
    el.del.hidden = true;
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
    el.title.textContent = d.title;
    el.status.hidden = false;
    el.body.hidden = false;
    applyStatus(el.status, d.status);
    el.created.textContent = d.created ? "作成 " + d.created : "";
    const req = d.request && KINDS.request.items.find((r) => r.id === d.request);
    el.request.textContent = d.request ? "元の要望: " + (req ? req.title : d.request) : "";
    el.body.textContent = d.body;
    el.error.hidden = true;
    this.renderQuestions();
    // 編集と削除は未着手のものだけ。タスク化を始めたあとに要望を書き換えると、タスクと食い違うため。
    const open = d.status === "open";
    el.edit.hidden = !(open && this.kind.editable);
    el.del.hidden = !open;
  }

  // 本文の下に質問を出す。質問中なら、未回答の質問に答える入力欄を出す。
  renderQuestions() {
    const questions = this.detail.questions || [];
    const asking = this.detail.status === "asking";
    this.el.questions.hidden = questions.length === 0;
    this.el.answerError.hidden = true;
    this.el.questionList.replaceChildren(...questions.map((q, i) => renderQuestion(q, i, asking)));
    this.el.answerActions.hidden = !(asking && questions.some((q) => !q.answer));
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
      this.onAnswered();
      await loadAll();
    } catch (err) {
      showError(this.el.answerError, "回答できませんでした: " + err.message);
    } finally {
      this.el.answerButton.disabled = false;
    }
  }

  async remove() {
    const d = this.detail;
    if (!confirm(`${this.kind.noun}「${d.title}」を削除します。元に戻せません。よろしいですか？`)) return;
    this.el.del.disabled = true;
    try {
      await api(docURL(this.kind, d.id), { method: "DELETE" });
      this.onDeleted();
      await loadAll();
    } catch (e) {
      showError(this.el.error, "削除できませんでした: " + e.message);
    } finally {
      this.el.del.disabled = false;
    }
  }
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

// 要望の詳細はダイアログで開く。
const requestDialog = document.getElementById("request-dialog");
const requestView = new DetailView(KINDS.request, document.getElementById("request-detail"), {
  visible: () => requestDialog.open,
  close: () => requestDialog.close(),
  deleted: () => requestDialog.close(),
  answered: () => requestDialog.close(),
});
requestView.open = async function (id) {
  try {
    await this.load(id);
  } catch (e) {
    showError(KINDS.request.error, "要望を開けませんでした: " + e.message);
    return;
  }
  requestDialog.showModal();
};
// ダイアログの外側(背景)のクリックで閉じる。
requestDialog.addEventListener("click", (e) => {
  if (e.target === requestDialog) requestDialog.close();
});

// タスクの詳細はページで開く。回答したら、そのページで回答済みの表示にする。
const taskPage = document.getElementById("page-task");
const taskView = new DetailView(KINDS.task, document.getElementById("task-detail"), {
  visible: () => !taskPage.hidden,
  close: () => go("#/"),
  deleted: () => go("#/"),
  answered: () => taskView.render(),
});
taskView.el.close.textContent = "一覧へ戻る";

// ---- 要望の追加・編集のページ ----

// 追加と編集で共用するページ。editingId が null なら追加、ID が入っていればその要望の編集。
const form = document.getElementById("request-form");
const formHeading = document.getElementById("request-form-heading");
const titleInput = document.getElementById("request-title");
const bodyInput = document.getElementById("request-body");
const formError = document.getElementById("request-form-error");
const submitButton = document.getElementById("request-submit");
let editingId = null;
// 一覧のページを出したあとに一度だけ呼ぶ処理。
let afterList = null;

// id を渡すとその要望の編集、省くと新規追加として表示する。
async function showForm(id) {
  form.reset();
  formError.hidden = true;
  editingId = id ?? null;
  formHeading.textContent = id ? "要望を編集" : "要望を追加";
  submitButton.textContent = id ? "保存" : "追加";
  submitButton.disabled = false;
  if (id) {
    try {
      const request = await api(docURL(KINDS.request, id));
      titleInput.value = request.title;
      bodyInput.value = request.body;
      if (request.status !== "open") {
        submitButton.disabled = true;
        showError(formError, "未着手の要望だけ編集できます。");
      }
    } catch (e) {
      submitButton.disabled = true;
      showError(formError, "要望を開けませんでした: " + e.message);
    }
  }
  titleInput.focus();
}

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
    // 編集したら、一覧に戻ったあとで保存した内容を詳細ダイアログで見せる。
    if (id) afterList = () => requestView.open(saved.id);
    go("#/");
  } catch (err) {
    showError(formError, (id ? "保存" : "追加") + "できませんでした: " + err.message);
    submitButton.disabled = false;
  }
});

// ---- ページの切り替え ----

// URL の # の後ろとページの対応。当てはまらなければ一覧に戻す。
const ROUTES = [
  [/^#\/requests\/new$/, "page-request-form", () => showForm()],
  [/^#\/requests\/([^/]+)\/edit$/, "page-request-form", (id) => showForm(id)],
  [/^#\/tasks\/([^/]+)$/, "page-task", async (id) => {
    try {
      await taskView.load(id);
    } catch (e) {
      taskView.showLoadError(e.message);
    }
  }],
  [/^(#\/?)?$/, "page-list", () => {
    const next = afterList;
    afterList = null;
    next?.();
  }],
];

async function route() {
  if (requestDialog.open) requestDialog.close();
  for (const [pattern, page, show] of ROUTES) {
    const m = location.hash.match(pattern);
    if (!m) continue;
    for (const p of document.querySelectorAll(".page")) p.hidden = p.id !== page;
    window.scrollTo(0, 0);
    await show(...m.slice(1).map(decodeURIComponent));
    await loadAll();
    return;
  }
  go("#/");
}

window.addEventListener("hashchange", route);
route();
