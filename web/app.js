import { mountWorkspaceHeader, workspaceBackDestination } from "./workspace-header/header.js";

const provider = location.pathname.startsWith("/provider/");
const audience = provider ? "provider" : "customer";
const workspace = provider ? "/provider" : "/app";
const auth = provider ? "/api/provider/v1/auth/session" : "/api/app/v1/auth/session";
const endpoint = `/api/${audience}/v1/applications/bills/bills`;
const legacyFixture = location.hostname === "127.0.0.1" && new URLSearchParams(location.search).get("fixture") === "1";
const status = document.querySelector("#status");
const content = document.querySelector("#content");
const sign = document.querySelector("#sign");
const header = mountWorkspaceHeader(document.querySelector("#workspace-header"), {
  backHref: workspace,
  title: document.querySelector("h1")
});

function element(tag, text, properties = {}) {
  const node = Object.assign(document.createElement(tag), properties);
  if (text) node.textContent = text;
  return node;
}

function newID() {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), byte => byte.toString(16).padStart(2, "0")).join("");
}

async function request(path, method = "GET", data) {
  const body = data === undefined ? undefined : JSON.stringify(data);
  const response = await fetch(path, {
    method, body, headers: body ? { "Content-Type": "application/json" } : undefined
  });
  const result = response.status === 204 ? null : await response.json().catch(() => null);
  if (!response.ok) {
    throw new Error(result?.detail || (response.status === 401 ? "Your session has expired. Sign in again." : `Request failed (${response.status}).`));
  }
  if (response.headers.get("X-Zonapp-Fixture") === "1") return { ...result, fixture: true };
  return result;
}

async function work(button, action) {
  if (button) button.disabled = true;
  status.textContent = "";
  try {
    await action();
  } catch (error) {
    status.textContent = error.message;
  } finally {
    if (button) button.disabled = false;
  }
}

function field(form, title, tag, attributes) {
  const input = element(tag, "", attributes);
  const label = element("label", title);
  label.append(input);
  form.append(label);
  return input;
}

const currency = new Intl.NumberFormat("en-IN", { style: "currency", currency: "INR" });
const frequencyLabels = {
  once: "Once", weekly: "Weekly", fortnightly: "Every two weeks", monthly: "Monthly", quarterly: "Quarterly", yearly: "Yearly"
};
function billCard(bill, attribution) {
  const card = element("article");
  const frequency = frequencyLabels[bill.frequency];
  card.append(element("h3", bill.name || bill.description));
  if (attribution) card.append(element("p", attribution));
  card.append(
    element("p", `${frequency ? `${frequency} · ` : ""}Due ${bill.due_date}`),
    element("strong", currency.format(bill.amount_minor / 100)),
    element("p", bill.paid_at ? `Paid · Reference ${bill.payment_reference}` : "Payment due")
  );
  return card;
}

async function customerScreen() {
  header.setPrevious(workspaceBackDestination({
    "/app": "Back to dashboard",
    "/app/": "Back to dashboard",
    "/app/offerings": "Back to offerings",
    "/app/offerings/": "Back to offerings",
    "/app/offerings/bills": "Back to offering details"
  }, { href: "/app", label: "Back to dashboard" }));
  const list = element("section");
  const summary = element("p");
  const more = element("button", "Load more", { type: "button", hidden: true });
  content.append(summary, list, more);
  let cursor = "";
  async function load() {
    const result = await request(cursor ? `${endpoint}?cursor=${cursor}` : endpoint);
    summary.textContent = `${result.due_count} ${result.due_count === 1 ? "bill" : "bills"} due`;
    if (!cursor && !result.bills.length) list.append(element("p", "Your issued bills will appear here."));
    for (const bill of result.bills) list.append(billCard(bill, bill.provider_name));
    cursor = result.next_cursor;
    more.hidden = !cursor;
  }
  more.onclick = () => work(more, load);
  await load();
}

async function providerScreen(workType, fixture) {
  const office = workType === "office";
  const launch = new URLSearchParams(location.search);
  let zones;
  let providerID;
  let providerRole;
  if (office) {
    header.setBack("/provider/office");
    zones = (await request("/api/provider/v1/office")).zonities;
    if (!zones.length) {
      content.append(element("p", "You need a Zonity Admin Team assignment to manage bills."));
      return;
    }
  } else {
    const context = fixture ? {
      selected_provider_id: "fixture-provider", role: "provider-admin",
      providers: [{ id: "fixture-provider", provider_type: "internal" }]
    } : await request("/api/provider/v1/provider/me");
    const providers = context.providers.filter(profile => profile.provider_type === "internal");
    if (!providers.length) {
      content.append(element("p", "Create or join an internal provider in the provider workspace to manage bills."));
      return;
    }
    const launchedProvider = launch.get("provider_id");
    if (launchedProvider) {
      providerID = providers.find(profile => profile.id === launchedProvider)?.id;
    } else if (providers.length === 1) {
      providerID = providers[0].id;
    }
    if (!providerID) {
      content.append(element("p", "Open Bills from your internal provider’s workspace."));
      return;
    }
    const scope = new URLSearchParams({ provider_id: providerID });
    const selected = context.selected_provider_id === providerID ? context : await request(`/api/provider/v1/provider/me?${scope}`);
    if (selected.selected_provider_id !== providerID) {
      content.append(element("p", "Open Bills from your internal provider’s workspace."));
      return;
    }
    providerRole = selected.role;
    header.setBack(`/provider?${scope}`);
    zones = (await request(billingURL())).zonities;
    if (!zones.length) {
      content.append(element("p", "There are no Zonities available for billing."));
      return;
    }
  }

  const launchedZonity = launch.get("zonity_id");
  const initialZone = zones.length === 1 ? zones[0].id : zones.find(item => item.id === launchedZonity)?.id ?? "";
  let currentZone = initialZone;
  let scheduleNavigation;
  let zonePicker;
  if (zones.length > 1) {
    const picker = field(content, "Zonity", "select", { required: true });
    zonePicker = picker;
    picker.append(element("option", "Choose a Zonity", { value: "", disabled: true, hidden: true }));
    for (const item of zones) picker.append(element("option", item.name, { value: item.id }));
    picker.value = initialZone;
    picker.onchange = () => {
      if (scheduleNavigation?.hasDraft() && !confirm("Discard unsaved bill schedule changes?")) {
        picker.value = currentZone;
        return;
      }
      return work(null, () => loadZonity(picker.value));
    };
  }
  const panels = element("div");
  content.append(panels);

  function billingURL(params = {}) {
    return scopedURL(endpoint, params);
  }

  function scopedURL(path, params) {
    const scope = office ? {} : { provider_id: providerID };
    return `${path}?${new URLSearchParams({ ...scope, ...params })}`;
  }

  async function loadZonity(zoneID) {
    currentZone = zoneID;
    scheduleNavigation?.dispose();
    scheduleNavigation = undefined;
    panels.replaceChildren();
    const selected = zones.find(item => item.id === zoneID);
    const role = selected && (office ? selected.role : providerRole);
    header.setContext(role, zones.length === 1 ? selected?.name : undefined);
    if (office) {
      const back = selected ? `/provider/office?${new URLSearchParams({ zonity_id: selected.id })}` : "/provider/office";
      header.setBack(back);
    }
    if (!selected) return;
    const zonity = selected.id;
    const schedulesPanel = element("section");
    const historyPanel = element("section");
    panels.append(schedulesPanel, historyPanel);
    const refreshHistory = providerHistory(historyPanel, params => billingURL({ zonity_id: zonity, ...params }), office);
    const scheduleURL = (id, params) => scopedURL(`${scheduleEndpoint}${id ? `/${id}` : ""}`, { zonity_id: zonity, ...params });
    try {
      scheduleNavigation = providerSchedules(schedulesPanel, scheduleURL, refreshHistory, historyPanel, zonePicker);
      await Promise.all([scheduleNavigation.load(), refreshHistory()]);
    } catch (error) {
      if (schedulesPanel.isConnected) throw error;
    }
  }
  await loadZonity(initialZone);
}

const scheduleEndpoint = "/api/provider/v1/applications/bills/schedules";
const monthFormatter = new Intl.DateTimeFormat("en-IN", { timeZone: "UTC", month: "long", year: "numeric" });
const dateFormatter = new Intl.DateTimeFormat("en-IN", { timeZone: "UTC", day: "numeric", month: "short", year: "numeric" });

function currentBillingDate() {
  const parts = new Intl.DateTimeFormat("en-IN", { timeZone: "Asia/Kolkata", year: "numeric", month: "2-digit", day: "2-digit" }).formatToParts();
  const { year, month, day } = Object.fromEntries(parts.map(part => [part.type, part.value]));
  return `${year}-${month}-${day}`;
}

function monthName(month) {
  return monthFormatter.format(new Date(`${month}-01T00:00:00Z`));
}

function dateName(date) {
  return dateFormatter.format(new Date(`${date}T00:00:00Z`));
}

function usesDates(frequency) {
  return frequency === "weekly" || frequency === "fortnightly";
}

function maskedPhone(suffix) {
  return /^[0-9]{4}$/.test(suffix) ? `+91 XXXXXX ${suffix}` : "Phone unavailable";
}

function providerSchedules(panel, scheduleURL, refreshHistory, historyPanel, zonePicker) {
  const editor = element("div");
  const list = element("div");
  const heading = element("h2", "Bill schedules");
  const add = element("button", "Add bill", { type: "button" });
  panel.append(heading, add, editor, list);
  panel.hidden = true;
  const drafts = new Map();
  const navigation = new AbortController();
  let current;
  let mayEdit = false;
  let opening = 0;

  function showDraft(draft) {
    const previous = current;
    current = draft;
    editor.replaceChildren();
    heading.hidden = list.hidden = historyPanel.hidden = !!draft;
    add.hidden = !!draft || !mayEdit;
    header.setPrevious(draft ? { label: "Back to schedules", onBack: leaveEditor } : undefined);
    if (zonePicker) zonePicker.disabled = !!draft;
    if (draft) {
      editor.append(draft.heading, draft.form);
      draft.form.querySelector("input").focus();
    } else if (previous) {
      (previous.opener.isConnected ? previous.opener : add).focus();
    }
  }

  function leaveEditor() {
    if (current && history.state?.billSchedule === current.entry) history.back();
  }

  window.addEventListener("popstate", () => {
    ++opening;
    showDraft([...drafts.values()].find(draft => draft.entry === history.state?.billSchedule));
  }, { signal: navigation.signal });
  const hasDraft = () => [...drafts.values()].some(draft => draft.dirty);
  window.addEventListener("beforeunload", event => {
    if (hasDraft()) {
      event.preventDefault();
      event.returnValue = "";
    }
  }, { signal: navigation.signal });

  function enterEditor(draft, opener) {
    draft.opener = opener;
    history.pushState({ ...history.state, billSchedule: draft.entry }, "");
    showDraft(draft);
  }

  async function load() {
    const { schedules, can_save: canSave } = await request(scheduleURL());
    if (!panel.isConnected) return;
    mayEdit = canSave;
    panel.hidden = !canSave && !schedules.length;
    add.hidden = !!current || !canSave;
    list.replaceChildren();
    if (!schedules.length) list.append(element("p", "No bill schedules yet."));
    for (const schedule of schedules) {
      const card = element("article");
      const name = schedule.name || schedule.description;
      const dated = usesDates(schedule.frequency);
      const end = dated ? dateName(schedule.end_date) : schedule.end_month && monthName(schedule.end_month);
      const frequency = end ? `${frequencyLabels[schedule.frequency]} through ${end}` : `Once in ${monthName(schedule.start_month)}`;
      const next = dated ? schedule.next_date && dateName(schedule.next_date) : schedule.next_month && monthName(schedule.next_month);
      card.append(
        element("h3", name),
        element("p", `${currency.format(schedule.amount_minor / 100)} per member · ${frequency}`),
        element("p", `${dated ? "" : `Due day ${schedule.due_day} · `}${next ? `Next bill ${next}` : "Completed"}`)
      );
      const actions = element("div", "", { className: "actions" });
      if (canSave) {
        const edit = element("button", "Edit", { type: "button", ariaLabel: `Edit ${name}` });
        edit.onclick = () => work(edit, () => openEditor(schedule, edit));
        actions.append(edit);
      }
      const remove = element("button", "Delete", { type: "button", ariaLabel: `Delete ${name}` });
      remove.onclick = () => {
        if (!confirm(`Delete “${name}”? Bills already issued will stay in history.`)) return;
        return work(remove, async () => {
          await request(scheduleURL(schedule.id, { version: schedule.version }), "DELETE");
          drafts.delete(schedule.id);
          await load();
          status.textContent = "Bill schedule deleted.";
          if (!add.hidden) add.focus();
        });
      };
      actions.append(remove);
      card.append(actions);
      list.append(card);
    }
  }

  async function openEditor(schedule, opener) {
    const key = schedule?.id ?? "";
    const requestID = ++opening;
    const existing = drafts.get(key);
    if (existing) {
      enterEditor(existing, opener);
      return;
    }
    const { recipients = [], can_save: canSave } = await request(scheduleURL(undefined, { roster: 1 }));
    if (!panel.isConnected || requestID !== opening) return;
    if (!canSave) throw new Error("You need billing access to save a schedule.");
    if (!recipients.length) throw new Error("This Zonity has no active members to bill.");
    const draft = { entry: newID(), opener, dirty: false };
    draft.heading = element("h2", schedule ? "Edit bill schedule" : "Add bill");
    draft.form = scheduleForm(schedule, recipients, async data => {
      await request(scheduleURL(schedule?.id), schedule ? "PUT" : "POST", data);
      drafts.delete(key);
      if (current === draft) leaveEditor();
      status.textContent = schedule ? "Bill schedule updated." : "Bill schedule created.";
      await Promise.all([load(), refreshHistory()]);
    }, () => {
      if (draft.dirty && !confirm("Discard unsaved bill schedule changes?")) return;
      drafts.delete(key);
      leaveEditor();
    });
    draft.form.addEventListener("input", () => { draft.dirty = true; });
    drafts.set(key, draft);
    enterEditor(draft, opener);
  }

  add.onclick = () => work(add, () => openEditor(null, add));
  return { load, hasDraft, dispose: () => navigation.abort() };
}

function scheduleForm(schedule, recipients, save, cancel) {
  const form = element("form");
  const today = currentBillingDate();
  const currentMonth = today.slice(0, 7);
  const name = field(form, "Bill name", "input", { required: true, maxLength: 200, value: schedule?.name ?? schedule?.description ?? "" });
  const amount = field(form, "Amount per member (₹)", "input", {
    type: "number", min: "0.01", max: "10000000", step: "0.01", required: true,
    value: schedule ? (schedule.amount_minor / 100).toFixed(2) : ""
  });
  const frequency = field(form, "Frequency", "select");
  for (const [value, label] of Object.entries(frequencyLabels)) frequency.append(element("option", label, { value }));
  frequency.value = schedule?.frequency ?? "monthly";
  const started = !!schedule?.started;
  const startMonth = field(form, "Start month", "input", {
    type: "month", min: started ? "" : currentMonth, readOnly: started,
    value: schedule?.start_month ?? schedule?.start_date?.slice(0, 7) ?? currentMonth
  });
  const endMonth = field(form, "Last billing month", "input", { type: "month", value: schedule?.end_month ?? "" });
  const day = field(form, "Due day of the month", "select");
  for (let number = 1; number <= 31; number++) day.append(element("option", String(number), { value: String(number) }));
  day.value = String(schedule?.due_day ?? 5);

  const startDate = field(form, "First bill date", "input", {
    type: "date", min: started ? "" : today, readOnly: started,
    value: schedule?.start_date ?? (started ? `${schedule.start_month}-01` : today)
  });
  const endDate = field(form, "Last bill date", "input", { type: "date", value: schedule?.end_date ?? "" });

  function showField(input, visible) {
    input.parentElement.hidden = !visible;
    input.disabled = !visible;
    input.required = visible;
  }

  function syncDates() {
    const dated = usesDates(frequency.value);
    showField(startMonth, !dated);
    showField(day, !dated);
    showField(endMonth, !dated && frequency.value !== "once");
    showField(startDate, dated);
    showField(endDate, dated);
    endMonth.min = startMonth.value;
    endDate.min = startDate.value;
  }
  frequency.onchange = startMonth.onchange = startDate.onchange = syncDates;
  syncDates();

  const people = element("fieldset");
  people.append(element("legend", "Recipients"));
  const selected = new Set(schedule?.recipient_ids);
  const suffixCounts = new Map();
  for (const member of recipients) suffixCounts.set(member.phone_suffix, (suffixCounts.get(member.phone_suffix) ?? 0) + 1);
  const choices = recipients.map(recipient => {
    const check = element("input", "", { type: "checkbox", checked: !schedule || selected.has(recipient.id) });
    const phone = maskedPhone(recipient.phone_suffix);
    const label = element("label", suffixCounts.get(recipient.phone_suffix) > 1 ? `${phone} · ${recipient.id.slice(-8)}` : phone);
    label.prepend(check);
    people.append(label);
    return { check, id: recipient.id };
  });
  const send = element("button", schedule ? "Save changes" : "Save bill", { type: "submit" });
  const close = element("button", "Cancel", { type: "button" });
  close.onclick = cancel;
  const actions = element("div", "", { className: "actions" });
  actions.append(send, close);
  form.append(element("p", "Each bill goes to these recipients. Update the list by editing the schedule."), people, actions);
  let previousData;
  let requestID;
  form.onsubmit = event => {
    event.preventDefault();
    const ids = choices.filter(choice => choice.check.checked).map(choice => choice.id);
    if (!ids.length) {
      status.textContent = "Select at least one recipient.";
      return;
    }
    const data = {
      name: name.value.trim(), amount_minor: Math.round(Number(amount.value) * 100), frequency: frequency.value, recipient_ids: ids
    };
    const dated = usesDates(frequency.value);
    if (dated) {
      data.start_date = startDate.value;
      data.end_date = endDate.value;
    } else {
      data.start_month = startMonth.value;
      data.due_day = Number(day.value);
      if (frequency.value !== "once") data.end_month = endMonth.value;
    }
    if (schedule) {
      data.version = schedule.version;
    } else {
      const issuesToday = dated ? startDate.value === today : startMonth.value === currentMonth;
      if (issuesToday && !confirm(`Save “${data.name}” and issue its first bill to ${ids.length} ${ids.length === 1 ? "member" : "members"}?`)) return;
      const serialized = JSON.stringify(data);
      if (serialized !== previousData) {
        requestID = newID();
        previousData = serialized;
      }
      data.request_id = requestID;
    }
    return work(send, async () => {
      form.inert = true;
      try {
        await save(data);
      } finally {
        form.inert = false;
      }
    });
  };
  return form;
}

function providerHistory(panel, billingURL, showProvider) {
  const controls = element("form");
  const month = field(controls, "Billing month", "input", { type: "month", required: true, value: currentBillingDate().slice(0, 7) });
  const view = element("button", "View month", { type: "submit" });
  controls.append(view);
  const result = element("div");
  panel.append(element("h2", "Issued bills"), controls, result);

  async function load() {
    const period = month.value;
    if (!period) return;
    const data = await request(billingURL({ month: period, history: 1 }));
    if (!panel.isConnected || month.value !== period) return;
    result.replaceChildren();
    if (!data.bills.length) {
      result.append(element("p", "There are no issued bills for this month."));
      return;
    }
    for (const bill of data.bills) {
      const card = billCard(bill, showProvider ? bill.provider_name : undefined);
      card.append(element("p", maskedPhone(bill.phone_suffix)));
      if (data.can_record && !bill.paid_at) {
        const payment = element("form");
        const reference = field(payment, "Payment reference", "input", { required: true, maxLength: 100 });
        const record = element("button", "Record payment", { type: "submit" });
        payment.append(record);
        payment.onsubmit = event => {
          event.preventDefault();
          return work(record, async () => {
            await request(billingURL({}), "PATCH", { bill_id: bill.id, payment_reference: reference.value });
            await load();
            status.textContent = "Payment recorded.";
          });
        };
        card.append(payment);
      }
      result.append(card);
    }
  }
  month.onchange = () => result.replaceChildren();
  controls.onsubmit = event => {
    event.preventDefault();
    return work(view, load);
  };
  return load;
}

async function start() {
  content.replaceChildren();
  header.setBack(workspace);
  header.setPrevious();
  header.setContext();
  const session = await request(auth);
  const fixture = session?.fixture || legacyFixture;
  if (!session?.authenticated) {
    if (fixture) {
      sign.hidden = false;
      sign.textContent = `Sign in as fixture ${audience}`;
      sign.onclick = () => work(sign, async () => {
        await request(`/_zon/fixture-session/${audience}`, "POST");
        sign.hidden = true;
        await start();
      });
    } else {
      content.append(element("a", `Sign in as ${audience}`, { href: `${workspace}/login` }));
    }
    return;
  }
  if (provider) await providerScreen(session.work_type, fixture);
  else await customerScreen();
}

work(null, start);
