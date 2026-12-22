// Small progressive enhancements for the admin UI. Every page works without this file.
(() => {
  const $ = (sel, root = document) => root.querySelector(sel);
  const $$ = (sel, root = document) => [...root.querySelectorAll(sel)];

  // Clickable table rows.
  document.addEventListener("click", (e) => {
    const row = e.target.closest("tr[data-href]");
    if (!row || e.target.closest("a, button, input, select, label, form")) return;
    if (e.metaKey || e.ctrlKey) window.open(row.dataset.href, "_blank");
    else location.href = row.dataset.href;
  });

  // Dialogs: [data-dialog="id"] opens, [data-close] closes, clicking the backdrop closes.
  document.addEventListener("click", (e) => {
    const opener = e.target.closest("[data-dialog]");
    if (opener) {
      e.preventDefault();
      const d = document.getElementById(opener.dataset.dialog);
      d?.showModal();
      $("input:not([type=hidden]), select, textarea", d)?.focus();
    }
    const closer = e.target.closest("[data-close]");
    if (closer) {
      e.preventDefault();
      closer.closest("dialog")?.close();
    }
  });
  $$("dialog").forEach((d) => d.addEventListener("click", (e) => { if (e.target === d) d.close(); }));
  $$("dialog[data-open]").forEach((d) => d.showModal());

  // Confirmations: <form data-confirm="Title" data-confirm-body="…" data-confirm-ok="Revoke">.
  const confirmDialog = $("#confirm-dialog");
  document.addEventListener("submit", (e) => {
    const form = e.target;
    if (!form.dataset.confirm || form.dataset.confirmed || !confirmDialog) return;
    e.preventDefault();
    $("[data-confirm-title]", confirmDialog).textContent = form.dataset.confirm;
    $("[data-confirm-body]", confirmDialog).textContent = form.dataset.confirmBody || "";
    const ok = $("[data-confirm-ok]", confirmDialog);
    ok.textContent = form.dataset.confirmOk || "Confirm";
    ok.className = "btn " + (form.dataset.confirmDanger !== undefined ? "btn-danger-solid" : "btn-primary");
    ok.onclick = () => { form.dataset.confirmed = "1"; confirmDialog.close(); form.requestSubmit(); };
    confirmDialog.showModal();
    ok.focus();
  });

  // Copy to clipboard: [data-copy="text"].
  document.addEventListener("click", async (e) => {
    const b = e.target.closest("[data-copy]");
    if (!b) return;
    e.preventDefault();
    try { await navigator.clipboard.writeText(b.dataset.copy); } catch { return; }
    const label = $("span", b) || b;
    const old = label.textContent;
    label.textContent = "Copied";
    setTimeout(() => (label.textContent = old), 1400);
  });

  // Reveal blurred secrets.
  document.addEventListener("click", (e) => {
    const b = e.target.closest("[data-reveal]");
    if (!b) return;
    const box = b.closest(".secret-box");
    box.toggleAttribute("data-hidden");
    $("span", b).textContent = box.hasAttribute("data-hidden") ? "Reveal" : "Hide";
  });

  // Auto-submitting filters.
  $$("select[data-autosubmit]").forEach((s) => s.addEventListener("change", () => s.form.requestSubmit()));

  // Toasts fade out.
  const toast = $(".toast");
  if (toast) setTimeout(() => toast.classList.add("hide"), 3800);

  // Expiry pickers: show the date input only when "On a date…" is chosen.
  $$("[data-expiry]").forEach((wrap) => {
    const select = $("select", wrap), date = $("input[type=date]", wrap);
    const sync = () => { date.hidden = select.value !== "date"; date.required = select.value === "date"; };
    select.addEventListener("change", () => { sync(); if (!date.hidden) date.focus(); });
    sync();
  });

  // "Bill to" picker on the new invoice page: search clients, or start a new one from what was typed.
  const picker = $("[data-client-picker]");
  if (picker) {
    const clients = JSON.parse($("#client-options-data")?.textContent || "null") || [];
    const mode = $("[data-mode]", picker), clientID = $("[data-client-id]", picker);
    const query = $("[data-query]", picker), list = $("[data-list]", picker);
    const nameInput = $("#new-name", picker);
    let items = [], active = 0;

    const initials = (name) => (name.match(/[\p{L}\p{N}]+/gu) || []).slice(0, 2).map((w) => w[0].toUpperCase()).join("") || "?";
    const el = (tag, cls, text) => { const e = document.createElement(tag); if (cls) e.className = cls; if (text != null) e.textContent = text; return e; };
    const avatar = (c) => {
      const a = el("span", "avatar avatar-sm" + (c.kind === "business" ? " avatar-business" : ""));
      if (c.kind === "business") a.innerHTML = $("[data-icon-building]")?.innerHTML || ""; else a.textContent = initials(c.name);
      return a;
    };
    const meta = (c) => [c.email || c.phone, c.app].filter(Boolean).join(" · ");

    const show = (m) => {
      mode.value = m;
      $$("[data-panel]", picker).forEach((p) => (p.hidden = p.dataset.panel !== m));
      nameInput.required = m === "new";
      list.hidden = true;
      query.setAttribute("aria-expanded", "false");
    };

    const render = () => {
      const term = query.value.trim().toLowerCase();
      const found = term ? clients.filter((c) => [c.name, c.email, c.phone, c.app].some((v) => (v || "").toLowerCase().includes(term))) : clients;
      items = found.slice(0, 8).map((c) => ({ client: c }));
      items.push({ newName: query.value.trim() });
      active = Math.min(active, items.length - 1);
      list.replaceChildren(...items.map((it, i) => {
        const li = el("li", "picker-item" + (i === active ? " active" : "") + (it.client ? "" : " picker-add"));
        li.id = "client-option-" + i;
        li.setAttribute("role", "option");
        if (it.client) {
          const what = el("div", "what");
          what.append(el("div", "primary", it.client.name), el("div", "secondary", meta(it.client)));
          li.append(avatar(it.client), what);
        } else {
          li.append(el("span", "picker-plus", "+"), el("span", null, it.newName ? `New client "${it.newName}"` : "New client"));
        }
        li.addEventListener("mousedown", (e) => { e.preventDefault(); choose(i); });
        return li;
      }));
      list.hidden = false;
      query.setAttribute("aria-expanded", "true");
      query.setAttribute("aria-activedescendant", "client-option-" + active);
    };

    const choose = (i) => {
      const it = items[i];
      if (!it) return;
      if (it.client) {
        const c = it.client;
        clientID.value = c.id;
        const av = avatar(c);
        av.setAttribute("data-picked-avatar", "");
        $("[data-picked-avatar]", picker).replaceWith(av);
        $("[data-picked-name]", picker).textContent = c.name;
        $("[data-picked-meta]", picker).textContent = meta(c);
        show("existing");
      } else {
        clientID.value = "";
        nameInput.value = it.newName;
        show("new");
        (it.newName ? $("#new-email", picker) : nameInput).focus();
      }
    };

    query.addEventListener("input", () => { active = 0; render(); });
    query.addEventListener("focus", render);
    query.addEventListener("blur", () => setTimeout(() => { list.hidden = true; query.setAttribute("aria-expanded", "false"); }, 120));
    query.addEventListener("keydown", (e) => {
      if (e.key === "ArrowDown" || e.key === "ArrowUp") {
        e.preventDefault();
        if (list.hidden) return render();
        active = (active + (e.key === "ArrowDown" ? 1 : -1) + items.length) % items.length;
        render();
      } else if (e.key === "Enter") {
        e.preventDefault(); // never submit the invoice from the search box
        if (!list.hidden) choose(active);
      } else if (e.key === "Escape") {
        list.hidden = true;
      }
    });
    $$("[data-change]", picker).forEach((b) => b.addEventListener("click", () => {
      clientID.value = "";
      show("");
      query.value = "";
      query.focus();
    }));
    show(mode.value);
  }

  // Uploads submit as soon as files are chosen or dropped.
  $$("form[data-upload]").forEach((form) => {
    const input = $("input[type=file]", form);
    const submit = () => { if (input.files.length) { form.classList.add("busy"); form.requestSubmit(); } };
    input.addEventListener("change", submit);
    if (!form.classList.contains("dropzone")) return;
    ["dragenter", "dragover"].forEach((t) => form.addEventListener(t, (e) => { e.preventDefault(); form.classList.add("over"); }));
    ["dragleave", "drop"].forEach((t) => form.addEventListener(t, () => form.classList.remove("over")));
    form.addEventListener("drop", (e) => { e.preventDefault(); input.files = e.dataTransfer.files; submit(); });
  });

  // Person/business toggle hides fields that don't apply and relabels the name.
  $$("[data-kind-form]").forEach((form) => {
    const sync = () => {
      const business = $("input[name=kind]:checked", form)?.value === "business";
      $$("[data-person-only]", form).forEach((el) => {
        el.hidden = business;
        $$("input", el).forEach((i) => (i.disabled = business));
      });
      $$("[data-name-label]", form).forEach((l) => (l.textContent = business ? l.dataset.business : l.dataset.person));
    };
    $$("input[name=kind]", form).forEach((r) => r.addEventListener("change", sync));
    sync();
  });

  // The app reference only applies to clients that belong to an app.
  $$("select[data-app-select]").forEach((select) => {
    const field = $("[data-app-only]", select.form);
    const sync = () => { field.hidden = select.value === ""; };
    select.addEventListener("change", sync);
    sync();
  });

  // Relationship labels: suggest the other side for common pairs.
  $$("[data-relation-form]").forEach((form) => {
    const pairs = { parent: "Child", child: "Parent", employer: "Employee", employee: "Employer",
      owner: "Business", business: "Owner", "referred by": "Referred", referred: "Referred by", client: "Provider" };
    const label = $("[name=label]", form), reverse = $("[name=reverse]", form);
    let touched = reverse.value !== "";
    reverse.addEventListener("input", () => (touched = reverse.value !== ""));
    label.addEventListener("input", () => {
      if (!touched) reverse.value = pairs[label.value.trim().toLowerCase()] || "";
    });
  });

  // Line item editor with live totals.
  const lines = $("[data-lines]");
  if (lines) {
    const tpl = $("#line-template");
    const fmt = new Intl.NumberFormat("en-US", { style: "currency", currency: "USD" });
    const cents = (v) => {
      const n = Number(String(v).replace(/[$,\s]/g, ""));
      return Number.isFinite(n) ? Math.round(n * 100) : NaN;
    };
    const recalc = () => {
      let total = 0, valid = true;
      $$("tr", lines).forEach((tr) => {
        const qtyRaw = $("[name=line_quantity]", tr).value.trim();
        const priceRaw = $("[name=line_price]", tr).value.trim();
        const qty = qtyRaw === "" ? 1 : Number(qtyRaw);
        const price = priceRaw === "" ? 0 : cents(priceRaw);
        const cell = $(".col-amount", tr);
        if (!Number.isInteger(qty) || Number.isNaN(price)) { cell.textContent = "—"; valid = false; return; }
        const amount = qty * price;
        total += amount;
        cell.textContent = priceRaw === "" ? "" : fmt.format(amount / 100);
      });
      $$("[data-total]").forEach((el) => (el.textContent = valid ? fmt.format(total / 100) : "—"));
    };
    lines.addEventListener("input", recalc);
    lines.addEventListener("click", (e) => {
      const rm = e.target.closest("[data-remove-line]");
      if (rm && $$("tr", lines).length > 1) { rm.closest("tr").remove(); recalc(); }
    });
    $("[data-add-line]")?.addEventListener("click", (e) => {
      e.preventDefault();
      lines.append(tpl.content.cloneNode(true));
      $$("tr", lines).at(-1).querySelector("input").focus();
    });
    recalc();
  }
})();
