"use strict";

const HOST_NAME = "com.kikimora.domain_manager";
const DOMAIN_RE = /^(?:\*\.)?(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$/;

const form = document.querySelector("#domain-form");
const domainInput = document.querySelector("#domain");
const submitButton = document.querySelector("#submit");
const statusNode = document.querySelector("#status");
const listStatusNode = document.querySelector("#list-status");
const filterInput = document.querySelector("#filter");
const refreshButton = document.querySelector("#refresh");
const roleOptionsNode = document.querySelector("#role-options");
const roleListsNode = document.querySelector("#role-lists");

// Each role is {name, state, domains: string[]}. Lists are read from the
// Kikimora core control socket through the native host.
let roles = [];
let selectedRole = "";

function setStatus(node, message, kind = "") {
  node.textContent = message;
  node.className = `status ${kind}`.trim();
}

function normalizeDomain(value) {
  let domain = value.trim().toLowerCase();

  if (domain.includes("://")) {
    domain = new URL(domain).hostname.toLowerCase();
  } else {
    domain = domain.split(/[/?#]/, 1)[0];
    domain = domain.replace(/:\d+$/, "");
  }

  domain = domain.replace(/\.$/, "");
  if (!DOMAIN_RE.test(domain)) {
    throw new Error("Введите обычное доменное имя, например example.com");
  }
  return domain;
}

function currentInputDomain() {
  try {
    return normalizeDomain(domainInput.value);
  } catch (_error) {
    return "";
  }
}

function nativeHostHint(error) {
  const message = error instanceof Error ? error.message : String(error);
  const hostMissing = message.includes("native messaging host") ||
    message.includes("Specified native messaging host");
  return hostMissing
    ? "Native host Kikimora не установлен. Запустите browser/chrome/install.sh."
    : message;
}

function sendNativeMessage(message) {
  return new Promise((resolve, reject) => {
    chrome.runtime.sendNativeMessage(HOST_NAME, message, (response) => {
      const error = chrome.runtime.lastError;
      if (error) {
        reject(new Error(error.message));
        return;
      }
      if (!response) {
        reject(new Error("Native host не вернул ответ"));
        return;
      }
      resolve(response);
    });
  });
}

function rolesFromResponse(response) {
  if (Array.isArray(response.roles)) {
    return response.roles
      .filter((role) => role && typeof role.name === "string")
      .map((role) => ({
        name: role.name,
        state: typeof role.state === "string" ? role.state : "",
        domains: Array.isArray(role.domains) ? role.domains.map(String) : []
      }));
  }
  const zones = response.zones && typeof response.zones === "object" ? response.zones : {};
  return Object.keys(zones).sort().map((name) => ({
    name,
    state: "",
    domains: Array.isArray(zones[name]) ? zones[name].map(String) : []
  }));
}

async function loadCurrentTab() {
  const [tab] = await chrome.tabs.query({active: true, currentWindow: true});
  if (!tab?.url) {
    throw new Error("Не удалось прочитать адрес текущей вкладки");
  }

  const url = new URL(tab.url);
  if (!["http:", "https:"].includes(url.protocol) || !url.hostname) {
    throw new Error("Откройте обычную HTTP/HTTPS-страницу или введите домен вручную");
  }
  domainInput.value = url.hostname.toLowerCase();
}

async function restoreRole() {
  const {lastZone = ""} = await chrome.storage.local.get("lastZone");
  selectedRole = typeof lastZone === "string" ? lastZone : "";
}

function chooseRole(name) {
  selectedRole = name;
  chrome.storage.local.set({lastZone: name}).catch(() => {});
}

function renderRoleOptions() {
  roleOptionsNode.replaceChildren();
  if (roles.length === 0) {
    const empty = document.createElement("p");
    empty.className = "empty-row";
    empty.textContent = "В Kikimora нет настроенных ролей";
    roleOptionsNode.append(empty);
    submitButton.disabled = true;
    return;
  }
  submitButton.disabled = false;

  for (const role of roles) {
    const label = document.createElement("label");
    label.className = "zone-option";

    const input = document.createElement("input");
    input.type = "radio";
    input.name = "role";
    input.value = role.name;
    input.checked = role.name === selectedRole;
    input.addEventListener("change", () => {
      if (input.checked) {
        chooseRole(role.name);
        renderRoleLists();
      }
    });

    const text = document.createElement("span");
    const strong = document.createElement("strong");
    strong.textContent = role.name;
    const small = document.createElement("small");
    small.textContent = role.state || "роль";
    text.append(strong, small);

    label.append(input, text);
    roleOptionsNode.append(label);
  }
}

function makeEmptyRow(message) {
  const item = document.createElement("li");
  item.className = "empty-row";
  item.textContent = message;
  return item;
}

function renderRoleList(role) {
  const filter = filterInput.value.trim().toLowerCase();
  const allDomains = role.domains;
  const visibleDomains = filter
    ? allDomains.filter((domain) => domain.includes(filter))
    : allDomains;
  const activeDomain = currentInputDomain();

  const card = document.createElement("div");
  card.className = "zone-list-card";

  const header = document.createElement("div");
  header.className = "zone-list-header";
  const title = document.createElement("strong");
  title.textContent = role.name;
  const count = document.createElement("span");
  count.className = "count";
  count.textContent = filter
    ? `${visibleDomains.length}/${allDomains.length}`
    : String(allDomains.length);
  header.append(title, count);

  const list = document.createElement("ul");
  list.className = "domain-list";
  list.setAttribute("aria-label", `Домены роли ${role.name}`);

  if (visibleDomains.length === 0) {
    list.append(makeEmptyRow(filter ? "Совпадений нет" : "Список пуст"));
  } else {
    for (const domain of visibleDomains) {
      const item = document.createElement("li");
      item.className = "domain-row";
      if (domain === activeDomain && role.name === selectedRole) {
        item.classList.add("current");
      }

      const name = document.createElement("span");
      name.className = "domain-name";
      name.textContent = domain;
      name.title = domain;

      const removeButton = document.createElement("button");
      removeButton.type = "button";
      removeButton.className = "delete-button";
      removeButton.textContent = "Удалить";
      removeButton.dataset.domain = domain;
      removeButton.dataset.zone = role.name;
      removeButton.setAttribute("aria-label", `Удалить ${domain} из ${role.name}`);
      removeButton.addEventListener("click", removeDomain);

      item.append(name, removeButton);
      list.append(item);
    }
  }

  card.append(header, list);
  return card;
}

function renderRoleLists() {
  roleListsNode.replaceChildren();
  if (roles.length === 0) {
    const empty = document.createElement("p");
    empty.className = "empty-row";
    empty.textContent = "Нет ролей для отображения";
    roleListsNode.append(empty);
    return;
  }
  for (const role of roles) roleListsNode.append(renderRoleList(role));
}

function renderAll() {
  renderRoleOptions();
  renderRoleLists();
}

async function loadDomains({silent = false} = {}) {
  refreshButton.disabled = true;
  if (!silent) setStatus(listStatusNode, "Загрузка списков…");

  try {
    const response = await sendNativeMessage({action: "list-domains"});
    if (!response.ok) {
      throw new Error(response.error || "Kikimora не вернула списки доменов");
    }

    roles = rolesFromResponse(response);
    if (!roles.some((role) => role.name === selectedRole)) {
      selectedRole = roles.length > 0 ? roles[0].name : "";
      if (selectedRole) chooseRole(selectedRole);
    }
    renderAll();
    if (!silent) setStatus(listStatusNode, "Списки обновлены", "success");
  } catch (error) {
    setStatus(listStatusNode, nativeHostHint(error), "error");
  } finally {
    refreshButton.disabled = false;
  }
}

async function removeDomain(event) {
  const button = event.currentTarget;
  const domain = button.dataset.domain;
  const zone = button.dataset.zone;
  if (!domain || !roles.some((role) => role.name === zone)) return;

  if (!window.confirm(`Удалить ${domain} из роли ${zone}?`)) return;

  button.disabled = true;
  setStatus(statusNode, `Удаление ${domain}…`);

  try {
    const response = await sendNativeMessage({
      action: "remove-domain",
      domain,
      zone
    });
    if (!response.ok) {
      throw new Error(response.error || "Kikimora отклонила удаление");
    }

    setStatus(statusNode, response.message || `Удалено из ${zone}`, "success");
    await loadDomains({silent: true});
  } catch (error) {
    setStatus(statusNode, nativeHostHint(error), "error");
    button.disabled = false;
  }
}

form.addEventListener("submit", async (event) => {
  event.preventDefault();
  setStatus(statusNode, "");

  let domain;
  try {
    domain = normalizeDomain(domainInput.value);
  } catch (error) {
    setStatus(statusNode, error.message, "error");
    return;
  }

  const role = roles.some((item) => item.name === selectedRole) ? selectedRole : "";
  if (!role) {
    setStatus(statusNode, "В Kikimora нет настроенных ролей", "error");
    return;
  }

  submitButton.disabled = true;
  submitButton.textContent = "Добавление…";

  try {
    chooseRole(role);
    const response = await sendNativeMessage({
      action: "add-domain",
      domain,
      zone: role
    });

    if (!response.ok) {
      throw new Error(response.error || "Kikimora отклонила запрос");
    }

    domainInput.value = response.domain || domain;
    setStatus(statusNode, response.message || `Добавлено в ${role}`, "success");
    await loadDomains({silent: true});
  } catch (error) {
    setStatus(statusNode, nativeHostHint(error), "error");
  } finally {
    submitButton.disabled = false;
    submitButton.textContent = "Добавить домен";
  }
});

filterInput.addEventListener("input", renderRoleLists);
domainInput.addEventListener("input", renderRoleLists);
refreshButton.addEventListener("click", () => loadDomains());

restoreRole()
  .then(() => {
    loadCurrentTab().catch((error) => setStatus(statusNode, error.message, "error"));
    return loadDomains();
  })
  .catch((error) => setStatus(statusNode, error.message, "error"));
