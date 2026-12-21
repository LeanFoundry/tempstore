"use strict";

(() => {
  const byId = (id) => document.getElementById(id);
  const form = byId("upload-form");
  const controls = byId("upload-controls");
  const input = byId("file-input");
  const dropzone = byId("dropzone");
  const expiry = byId("expiry");
  const customDuration = byId("custom-duration");
  const customUnit = byId("custom-unit");
  const tokenInput = byId("upload-token");
  const progress = byId("progress-bar");
  const feedback = byId("feedback");
  let config = null;
  let selected = [];
  let uploading = false;
  let cancelRequested = false;
  let activeRequest = null;
  let dragDepth = 0;
  const resultTimers = [];
  const previewURLs = new Set();

  function releasePreviews() {
    for (const url of previewURLs) URL.revokeObjectURL(url);
    previewURLs.clear();
  }

  function announce(message, error = false) {
    feedback.textContent = message;
    feedback.classList.toggle("error", error);
  }

  function formatSize(bytes) {
    if (bytes === 0) return "0 B";
    const units = ["B", "KiB", "MiB", "GiB", "TiB"];
    const power = Math.min(Math.floor(Math.log(bytes) / Math.log(1024)), units.length - 1);
    return `${new Intl.NumberFormat(undefined, { maximumFractionDigits: power ? 1 : 0 }).format(bytes / (1024 ** power))} ${units[power]}`;
  }

  function formatDuration(seconds) {
    for (const [unit, name] of [[86400, "day"], [3600, "hour"], [60, "minute"], [1, "second"]]) {
      if (seconds >= unit && seconds % unit === 0) {
        const count = seconds / unit;
        return `${count} ${name}${count === 1 ? "" : "s"}`;
      }
    }
    return `${new Intl.NumberFormat(undefined, { maximumFractionDigits: 3 }).format(seconds)} seconds`;
  }

  function option(value, label) {
    const node = document.createElement("option");
    node.value = value;
    node.textContent = label;
    return node;
  }

  function configureExpiry() {
    expiry.replaceChildren();
    const values = new Set([config.default_ttl_seconds]);
    for (const value of [60, 600, 1800, 3600, 21600, 86400, 604800]) {
      if (value <= config.max_ttl_seconds) values.add(value);
    }
    for (const value of [...values].sort((a, b) => a - b)) {
      const suffix = value === config.default_ttl_seconds ? " (default)" : "";
      expiry.append(option(String(value), formatDuration(value) + suffix));
    }
    expiry.append(option("custom", "Custom duration…"));
    expiry.value = String(config.default_ttl_seconds);
    byId("expiry-help").textContent = `Maximum ${formatDuration(config.max_ttl_seconds)}. Time starts when each upload completes.`;
    for (const unit of customUnit.options) unit.disabled = Number(unit.value) > config.max_ttl_seconds;
    if (customUnit.selectedOptions[0].disabled) customUnit.value = "1";
    updateCustomExpiry();
  }

  function updateCustomExpiry() {
    const custom = expiry.value === "custom";
    byId("custom-expiry").hidden = !custom;
    customDuration.required = custom;
    customDuration.disabled = !custom;
    customUnit.disabled = !custom;
    customDuration.max = String(Math.floor(config.max_ttl_seconds / Number(customUnit.value)));
    byId("custom-help").textContent = `Whole numbers only; maximum ${formatDuration(config.max_ttl_seconds)}.`;
  }

  async function loadConfig() {
    controls.disabled = true;
    byId("retry-config").hidden = true;
    const notice = byId("config-notice");
    notice.classList.remove("error");
    notice.textContent = "Loading upload settings…";
    const controller = new AbortController();
    const timeout = setTimeout(() => controller.abort(), 15000);
    try {
      const response = await fetch("/api/config", { signal: controller.signal, headers: { Accept: "application/json" }, cache: "no-store" });
      if (!response.ok) throw new Error(`Server returned HTTP ${response.status}.`);
      const settings = await response.json();
      if (!settings || !Number.isFinite(settings.default_ttl_seconds) || settings.default_ttl_seconds <= 0 ||
          !Number.isFinite(settings.max_ttl_seconds) || settings.max_ttl_seconds < settings.default_ttl_seconds ||
          !Number.isSafeInteger(settings.max_file_size) || settings.max_file_size <= 0 ||
          typeof settings.authentication_required !== "boolean") {
        throw new Error("The server returned invalid upload settings.");
      }
      config = settings;
      configureExpiry();
      byId("token-field").hidden = !config.authentication_required;
      tokenInput.required = config.authentication_required;
      tokenInput.disabled = !config.authentication_required;
      byId("file-limits").textContent = `Any file type · up to ${formatSize(config.max_file_size)} per file`;
      notice.textContent = `Default expiry: ${formatDuration(config.default_ttl_seconds)} · Maximum: ${formatDuration(config.max_ttl_seconds)} · ${formatSize(config.max_file_size)} per file`;
      byId("docs-limits").textContent = `This server allows ${formatSize(config.max_file_size)} per file. The default lifetime is ${formatDuration(config.default_ttl_seconds)}, and the maximum is ${formatDuration(config.max_ttl_seconds)}.`;
      const exampleDuration = Math.min(1800, config.default_ttl_seconds);
      byId("docs-upload-example").textContent = [
        "curl --fail-with-body \\",
        "  -F 'file=@./example.zip' \\",
        `  -F 'expires_in=${exampleDuration}s' \\`,
        `  '${window.location.origin}/api/files'`,
      ].join("\n");
      byId("docs-auth-status").textContent = config.authentication_required
        ? "This server requires an upload token. Add the header below to your curl command. Export your token in your shell first; never include it in a download link."
        : "This server currently accepts uploads without a token. If the operator enables authentication, add the header below. Export your token in your shell first; never include it in a download link.";
      controls.disabled = false;
      renderSelection();
    } catch (error) {
      config = null;
      notice.classList.add("error");
      notice.textContent = `Upload settings could not be loaded. ${error.name === "AbortError" ? "The request timed out." : error.message} Uploads are disabled until settings are available.`;
      byId("retry-config").hidden = false;
    } finally {
      clearTimeout(timeout);
    }
  }

  function renderSelection() {
    releasePreviews();
    byId("selection").hidden = selected.length === 0;
    byId("selection-count").textContent = `(${selected.length})`;
    byId("upload-button").disabled = !selected.length || uploading;
    const list = byId("selected-files");
    list.replaceChildren();
    selected.forEach((file, index) => {
      const item = document.createElement("li");
      if (/^image\/(png|jpeg|gif|webp|avif|bmp|x-icon|vnd\.microsoft\.icon)$/i.test(file.type)) {
        const preview = document.createElement("img");
        preview.className = "file-preview";
        preview.alt = `Preview of ${file.name || "pasted image"}`;
        preview.decoding = "async";
        const url = URL.createObjectURL(file);
        previewURLs.add(url);
        preview.addEventListener("error", () => {
          URL.revokeObjectURL(url);
          previewURLs.delete(url);
          const unavailable = document.createElement("span");
          unavailable.className = "preview-unavailable";
          unavailable.textContent = "Preview unavailable";
          preview.replaceWith(unavailable);
        }, { once: true });
        preview.src = url;
        item.append(preview);
      }
      const name = document.createElement("span");
      name.className = "file-name";
      name.textContent = file.name || "Untitled file";
      const size = document.createElement("span");
      size.className = "file-size";
      size.textContent = formatSize(file.size);
      const remove = document.createElement("button");
      remove.type = "button";
      remove.className = "remove-file";
      remove.textContent = "×";
      remove.setAttribute("aria-label", `Remove ${file.name || "untitled file"}`);
      remove.addEventListener("click", () => {
        selected.splice(index, 1);
        renderSelection();
        announce(`${file.name || "File"} removed.`);
        if (!selected.length) dropzone.focus();
        else byId("selected-files").querySelectorAll("button")[Math.min(index, selected.length - 1)].focus();
      });
      item.append(name, size, remove);
      list.append(item);
    });
  }

  function addFiles(files) {
    if (!config || uploading) return;
    const incoming = Array.from(files);
    if (!incoming.length) return;
    const rejected = [];
    let added = 0;
    for (const file of incoming) {
      if (file.size > config.max_file_size) rejected.push(file.name || "Untitled file");
      else { selected.push(file); added++; }
    }
    renderSelection();
    let message = `${added} file${added === 1 ? "" : "s"} added. ${selected.length} ready to upload.`;
    if (rejected.length) message += ` Too large (maximum ${formatSize(config.max_file_size)} each): ${rejected.join(", ")}.`;
    announce(message, rejected.length > 0);
  }

  function uploadFile(file, duration, token, index, count) {
    return new Promise((resolve, reject) => {
      const xhr = new XMLHttpRequest();
      activeRequest = xhr;
      xhr.open("POST", "/api/files");
      xhr.setRequestHeader("Accept", "application/json");
      if (config.authentication_required) xhr.setRequestHeader("Authorization", `Bearer ${token}`);
      byId("progress-label").textContent = `Uploading ${index + 1} of ${count}: ${file.name || "Untitled file"}`;
      byId("progress-detail").textContent = "Connecting…";
      progress.value = 0;
      xhr.upload.addEventListener("progress", (event) => {
        if (event.lengthComputable) {
          const percent = Math.min(100, Math.round(event.loaded / event.total * 100));
          progress.value = percent;
          byId("progress-detail").textContent = percent === 100 ? "Upload sent. Waiting for the server…" : `${percent}% · ${formatSize(event.loaded)} of ${formatSize(event.total)} sent`;
        } else {
          progress.removeAttribute("value");
          byId("progress-detail").textContent = `${formatSize(event.loaded)} sent`;
        }
      });
      xhr.addEventListener("load", () => {
        let data;
        try { data = JSON.parse(xhr.responseText); } catch { /* Handled with the HTTP status below. */ }
        if (xhr.status !== 201) {
          reject(new Error(data && typeof data.error === "string" ? data.error : `Upload failed (HTTP ${xhr.status}).`));
          return;
        }
        if (!data || typeof data.url !== "string" || typeof data.filename !== "string" ||
            !Number.isSafeInteger(data.size) || data.size < 0 || typeof data.expires_at !== "string" ||
            !Number.isFinite(Date.parse(data.expires_at))) {
          reject(new Error("The upload returned an invalid response. A share link could not be read."));
          return;
        }
        try {
          const url = new URL(data.url, window.location.origin);
          if (url.protocol !== "http:" && url.protocol !== "https:") throw new Error("Unsupported link protocol.");
          data.url = url.href;
          resolve(data);
        } catch {
          reject(new Error("The server returned an invalid download link."));
        }
      });
      xhr.addEventListener("error", () => reject(new Error("Connection failed. Check your connection and try again.")));
      xhr.addEventListener("abort", () => reject(new DOMException("Upload cancelled.", "AbortError")));
      const body = new FormData();
      body.append("expires_in", `${duration}s`);
      body.append("file", file, file.name || "untitled");
      xhr.send(body);
    });
  }

  function addFailure(file, error) {
    const card = document.createElement("li");
    card.className = "result failed";
    const name = document.createElement("h3");
    name.textContent = file.name || "Untitled file";
    const detail = document.createElement("p");
    detail.className = "result-meta";
    detail.textContent = `${error.message} The file remains selected so you can retry.`;
    card.append(name, detail);
    byId("results").append(card);
    byId("results-section").hidden = false;
  }

  function addResult(data) {
    const card = document.createElement("li");
    card.className = "result";
    const heading = document.createElement("div");
    heading.className = "result-heading";
    const name = document.createElement("h3");
    name.textContent = data.filename;
    const size = document.createElement("span");
    size.className = "file-size";
    size.textContent = formatSize(data.size);
    heading.append(name, size);
    const meta = document.createElement("p");
    meta.className = "result-meta";
    const expiryTime = document.createElement("time");
    expiryTime.dateTime = data.expires_at;
    expiryTime.textContent = new Date(data.expires_at).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "long" });
    const countdown = document.createElement("span");
    countdown.className = "countdown";
    meta.append("Expires ", expiryTime, " · ", countdown);
    const row = document.createElement("div");
    row.className = "result-link-row";
    const link = document.createElement("a");
    link.className = "share-link";
    link.href = data.url;
    link.textContent = data.url;
    link.setAttribute("download", data.filename);
    const copy = document.createElement("button");
    copy.type = "button";
    copy.className = "copy-button";
    copy.textContent = "Copy link";
    copy.setAttribute("aria-label", `Copy download link for ${data.filename}`);
    copy.addEventListener("click", async () => {
      try {
        if (!navigator.clipboard || !window.isSecureContext) throw new Error("Clipboard unavailable");
        await navigator.clipboard.writeText(data.url);
        copy.textContent = "Copied";
        announce(`Link copied for ${data.filename}.`);
        setTimeout(() => { if (!copy.disabled) copy.textContent = "Copy link"; }, 2000);
      } catch {
        const range = document.createRange();
        range.selectNodeContents(link);
        const selection = window.getSelection();
        if (selection) { selection.removeAllRanges(); selection.addRange(range); }
        announce("Could not copy automatically. Select the link and use your device’s Copy command.", true);
      }
    });
    row.append(link, copy);
    card.append(heading, meta, row);
    byId("results").append(card);
    byId("results-section").hidden = false;
    const timer = { expiresAt: Date.parse(data.expires_at), card, countdown, link, copy, expired: false };
    resultTimers.push(timer);
    updateCountdown(timer);
  }

  function updateCountdown(result) {
    if (result.expired) return;
    const remaining = Math.ceil((result.expiresAt - Date.now()) / 1000);
    if (remaining <= 0) {
      result.expired = true;
      result.card.classList.add("expired");
      result.countdown.textContent = "Expired — link no longer available";
      result.link.removeAttribute("href");
      result.link.setAttribute("aria-disabled", "true");
      result.copy.disabled = true;
      result.copy.textContent = "Expired";
      return;
    }
    let label;
    if (remaining >= 86400) label = `${Math.floor(remaining / 86400)}d ${Math.floor(remaining % 86400 / 3600)}h`;
    else if (remaining >= 3600) label = `${Math.floor(remaining / 3600)}h ${Math.floor(remaining % 3600 / 60)}m`;
    else if (remaining >= 60) label = `${Math.floor(remaining / 60)}m ${remaining % 60}s`;
    else label = `${remaining}s`;
    result.countdown.textContent = `${label} left`;
  }

  form.addEventListener("submit", async (event) => {
    event.preventDefault();
    if (!config || uploading || !selected.length) return;
    const duration = expiry.value === "custom" ? Number(customDuration.value) * Number(customUnit.value) : Number(expiry.value);
    if (!Number.isFinite(duration) || duration <= 0 || duration > config.max_ttl_seconds ||
        (expiry.value === "custom" && !Number.isInteger(Number(customDuration.value)))) {
      announce(`Choose a positive duration no longer than ${formatDuration(config.max_ttl_seconds)}. Custom durations must use whole numbers.`, true);
      if (expiry.value === "custom") customDuration.focus();
      return;
    }
    const token = tokenInput.value;
    if (config.authentication_required && !token.trim()) {
      announce("Enter the upload token required by this server.", true);
      tokenInput.focus();
      return;
    }
    const queue = selected.slice();
    uploading = true;
    cancelRequested = false;
    controls.disabled = true;
    byId("upload-progress").hidden = false;
    byId("cancel-upload").disabled = false;
    announce(`Uploading ${queue.length} file${queue.length === 1 ? "" : "s"}.`);
    let successes = 0;
    let failures = 0;
    try {
      for (let index = 0; index < queue.length; index++) {
        if (cancelRequested) break;
        const file = queue[index];
        try {
          const data = await uploadFile(file, duration, token, index, queue.length);
          addResult(data);
          const position = selected.indexOf(file);
          if (position !== -1) selected.splice(position, 1);
          successes++;
          announce(`${successes} uploaded. ${index + 1} of ${queue.length} files processed.`);
        } catch (error) {
          if (error.name === "AbortError") break;
          failures++;
          addFailure(file, error);
        } finally {
          activeRequest = null;
        }
      }
    } finally {
      uploading = false;
      controls.disabled = false;
      byId("upload-progress").hidden = true;
      renderSelection();
      const summary = `${successes} file${successes === 1 ? "" : "s"} uploaded${failures ? `, ${failures} failed` : ""}.`;
      announce(cancelRequested ? `${summary} Upload cancelled. Unfinished files remain selected. A file already sent may still be stored on the server.` : summary, failures > 0);
      if (selected.length) byId("upload-button").focus();
      else dropzone.focus();
    }
  });

  dropzone.addEventListener("click", () => input.click());
  input.addEventListener("change", () => { addFiles(input.files); input.value = ""; });
  byId("clear-files").addEventListener("click", () => { selected = []; renderSelection(); announce("Selection cleared."); dropzone.focus(); });
  expiry.addEventListener("change", updateCustomExpiry);
  customUnit.addEventListener("change", updateCustomExpiry);
  byId("retry-config").addEventListener("click", loadConfig);
  byId("cancel-upload").addEventListener("click", () => {
    cancelRequested = true;
    byId("cancel-upload").disabled = true;
    if (activeRequest) activeRequest.abort();
  });

  // Prevent the browser from navigating to a file dropped outside the target.
  document.addEventListener("dragover", (event) => {
    if (Array.from(event.dataTransfer.types).includes("Files")) event.preventDefault();
  });
  document.addEventListener("drop", (event) => {
    if (Array.from(event.dataTransfer.types).includes("Files")) event.preventDefault();
    dragDepth = 0;
    dropzone.classList.remove("dragover");
  });
  dropzone.addEventListener("dragenter", (event) => {
    event.preventDefault();
    dragDepth++;
    if (config && !uploading) dropzone.classList.add("dragover");
  });
  dropzone.addEventListener("dragleave", () => {
    dragDepth = Math.max(0, dragDepth - 1);
    if (!dragDepth) dropzone.classList.remove("dragover");
  });
  dropzone.addEventListener("dragover", (event) => { event.preventDefault(); event.dataTransfer.dropEffect = config && !uploading ? "copy" : "none"; });
  dropzone.addEventListener("drop", (event) => { event.preventDefault(); addFiles(event.dataTransfer.files); });
  document.addEventListener("paste", (event) => {
    const target = event.target;
    if (target instanceof Element && (target.closest("input, textarea, select") || target.isContentEditable)) return;
    const files = event.clipboardData && event.clipboardData.files;
    if (files && files.length && config && !uploading) { event.preventDefault(); addFiles(files); }
  });
  setInterval(() => { for (const result of resultTimers) updateCountdown(result); }, 1000);
  document.addEventListener("visibilitychange", () => { if (!document.hidden) for (const result of resultTimers) updateCountdown(result); });
  loadConfig();
})();
