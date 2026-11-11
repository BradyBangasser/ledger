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

  // Bill-to switcher on the new invoice page.
  const billTo = $("[data-bill-to]");
  if (billTo) {
    const sync = () => {
      const mode = $("input[name=bill_to]:checked", billTo).value;
      $$("[data-bill]", billTo).forEach((panel) => {
        const on = panel.dataset.bill === mode;
        panel.hidden = !on;
        $$("input, select", panel).forEach((el) => (el.disabled = !on));
      });
    };
    $$("input[name=bill_to]", billTo).forEach((r) => r.addEventListener("change", sync));
    sync();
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

  // Person/business toggle hides fields that don't apply.
  $$("[data-kind-form]").forEach((form) => {
    const sync = () => {
      const business = $("input[name=kind]:checked", form)?.value === "business";
      $$("[data-person-only]", form).forEach((el) => {
        el.hidden = business;
        $$("input", el).forEach((i) => (i.disabled = business));
      });
    };
    $$("input[name=kind]", form).forEach((r) => r.addEventListener("change", sync));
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
