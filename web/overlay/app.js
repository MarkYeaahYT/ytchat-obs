(() => {
  const params = new URLSearchParams(window.location.search);
  const displayDurationMs = Math.max(2000, Number(params.get("duration")) || 6000);
  const position = params.get("position") || "bottom";
  const maxChatMessages = Math.min(100, Math.max(5, Number(params.get("maxMessages")) || 25));
  const rawFade = params.get("fade");
  const chatFadeMs = rawFade === null ? 15000 : Math.max(0, Number(rawFade) || 0);

  const rawUrlMode = (params.get("mode") || "").toLowerCase();
  const pinnedMode = isValidMode(rawUrlMode) ? rawUrlMode : null;
  const rawVolume = params.get("volume");
  const pinnedVolume = rawVolume !== null && rawVolume.trim() !== "" && !Number.isNaN(Number(rawVolume));
  let ttsVolume = pinnedVolume ? normalizeVolume(Number(rawVolume)) : 1.0;

  const modeTts = { a: true, b: false, c: false };
  const rawUrlTts = params.get("tts");
  if (rawUrlTts === "0") {
    modeTts.a = false;
    modeTts.b = false;
    modeTts.c = false;
  } else if (rawUrlTts === "1") {
    modeTts.a = true;
    modeTts.b = true;
    modeTts.c = true;
  }

  const AUTHOR_COLORS = [
    "#ff7b72",
    "#ffa657",
    "#f2cc60",
    "#7ee787",
    "#79c0ff",
    "#d2a8ff",
    "#ff9bce",
    "#56d4dd",
  ];

  const stage = document.getElementById("stage");
  const alertContainer = document.getElementById("alert-container");
  const chatboxContainer = document.getElementById("chatbox-container");
  const modeCContainer = document.getElementById("mode-c-container");

  if (position === "top") stage.classList.add("pos-top");
  if (position === "center") stage.classList.add("pos-center");

  let currentMode = pinnedMode || "a";
  const queue = [];
  let isShowing = false;
  let activeTimer = null;
  let activeCard = null;
  let reconnectDelay = 1000;

  function isValidMode(mode) {
    return mode === "a" || mode === "b" || mode === "c";
  }

  function normalizeVolume(value) {
    if (typeof value !== "number" || Number.isNaN(value)) return 1.0;
    const scaled = value > 1 && value <= 100 ? value / 100 : value;
    return Math.min(1, Math.max(0, scaled));
  }

  function isTtsEnabled() {
    return Boolean(modeTts[currentMode]);
  }

  function applyMode(nextMode) {
    if (!isValidMode(nextMode)) return;

    const changed = nextMode !== currentMode;
    currentMode = nextMode;
    stage.dataset.mode = currentMode;

    alertContainer.hidden = currentMode !== "a";
    chatboxContainer.hidden = currentMode !== "b";
    modeCContainer.hidden = currentMode !== "c";

    if (changed && currentMode !== "a") {
      resetModeAState();
    }
    if (changed && "speechSynthesis" in window) {
      window.speechSynthesis.cancel();
    }
    if (currentMode === "c" && modeCContainer.childElementCount === 0) {
      renderModeC(null);
    }
  }

  function resetModeAState() {
    if (activeTimer) {
      clearTimeout(activeTimer);
      activeTimer = null;
    }
    queue.length = 0;
    isShowing = false;
    activeCard = null;
    alertContainer.innerHTML = "";
  }

  async function syncModeFromServer() {
    if (pinnedMode && pinnedVolume) return;
    try {
      const res = await fetch("/api/status");
      if (!res.ok) return;
      const data = await res.json();
      if (!pinnedMode && data && isValidMode(data.mode)) {
        applyMode(data.mode);
      }
      if (!pinnedVolume && data && typeof data.ttsVolume === "number") {
        ttsVolume = normalizeVolume(data.ttsVolume);
      }
    } catch (err) {
      console.debug("Failed to sync initial state:", err);
    }
  }

  function connectWS() {
    const proto = window.location.protocol === "https:" ? "wss:" : "ws:";
    const ws = new WebSocket(`${proto}//${window.location.host}/ws`);

    ws.onopen = () => {
      reconnectDelay = 1000;
      syncModeFromServer();
    };

    ws.onmessage = (event) => {
      try {
        const data = JSON.parse(event.data);
        handleEvent(data);
      } catch (err) {
        console.error("Invalid WS payload:", err);
      }
    };

    ws.onclose = () => {
      setTimeout(connectWS, reconnectDelay);
      reconnectDelay = Math.min(reconnectDelay * 2, 10000);
    };

    ws.onerror = () => {
      ws.close();
    };
  }

  function handleEvent(ev) {
    if (!ev || !ev.type) return;

    if (ev.type === "control") {
      handleControlEvent(ev);
      return;
    }

    if (!["chat", "superchat", "supersticker", "membership"].includes(ev.type)) {
      return;
    }

    if (currentMode === "a") {
      queue.push(ev);
      if (!isShowing) {
        processQueue();
      }
    } else if (currentMode === "b") {
      appendChatboxMessage(ev);
      speakAlert(ev);
    } else if (currentMode === "c") {
      renderModeC(ev);
    }
  }

  function handleControlEvent(ev) {
    if (ev.action === "skip") {
      if (currentMode === "a") {
        dismissCurrent();
      }
      return;
    }
    if (ev.action === "clear") {
      resetModeAState();
      chatboxContainer.innerHTML = "";
      if (currentMode === "c") {
        renderModeC(null);
      }
      if ("speechSynthesis" in window) {
        window.speechSynthesis.cancel();
      }
      return;
    }
    if (ev.action === "tts_toggle") {
      modeTts[currentMode] = typeof ev.enabled === "boolean" ? ev.enabled : !modeTts[currentMode];
      if (!isTtsEnabled()) {
        stopAllTts();
      }
      return;
    }
    if (ev.action === "tts_volume" && typeof ev.volume === "number") {
      ttsVolume = normalizeVolume(ev.volume);
      if (activeAudio) {
        activeAudio.volume = ttsVolume;
      }
      return;
    }
    if (ev.action === "set_mode" && !pinnedMode) {
      applyMode((ev.mode || "").toLowerCase());
    }
  }

  /* === Mode A: Saweria Alert === */
  function processQueue() {
    if (currentMode !== "a" || queue.length === 0) {
      isShowing = false;
      return;
    }
    isShowing = true;
    const item = queue.shift();
    renderAlert(item);
  }

  function renderAlert(item) {
    alertContainer.innerHTML = "";

    const card = document.createElement("article");
    card.className = `alert-card type-${item.type}`;
    if (item.tierColor) {
      card.style.setProperty("--tier-color", item.tierColor);
    }

    const header = document.createElement("header");
    header.className = "alert-header";

    const authorWrap = document.createElement("div");
    authorWrap.className = "author-wrap";
    authorWrap.appendChild(createAvatarElement(item, "avatar", "avatar-fallback"));

    const meta = document.createElement("div");
    meta.className = "author-meta";

    const nameEl = document.createElement("div");
    nameEl.className = "author-name";
    nameEl.textContent = item.author || "Penonton";
    meta.appendChild(nameEl);

    const badgesEl = buildBadges(item, "badges", "badge");
    if (badgesEl.childElementCount > 0) {
      meta.appendChild(badgesEl);
    }

    authorWrap.appendChild(meta);
    header.appendChild(authorWrap);

    if (item.amount) {
      const amountPill = document.createElement("div");
      amountPill.className = "amount-pill";
      amountPill.textContent = item.amount;
      header.appendChild(amountPill);
    }

    card.appendChild(header);

    if (item.message) {
      const body = document.createElement("div");
      body.className = "alert-body";
      const msgEl = document.createElement("p");
      msgEl.className = "alert-message";
      msgEl.textContent = item.message;
      body.appendChild(msgEl);
      card.appendChild(body);
    }

    const progress = document.createElement("div");
    progress.className = "alert-progress";
    const bar = document.createElement("div");
    bar.className = "alert-progress-bar";
    bar.style.setProperty("--duration", `${displayDurationMs}ms`);
    progress.appendChild(bar);
    card.appendChild(progress);

    alertContainer.appendChild(card);
    activeCard = card;

    speakAlert(item);

    activeTimer = setTimeout(() => {
      dismissCurrent();
    }, displayDurationMs);
  }

  function dismissCurrent() {
    if (activeTimer) {
      clearTimeout(activeTimer);
      activeTimer = null;
    }
    stopAllTts();
    if (!activeCard) {
      processQueue();
      return;
    }

    const card = activeCard;
    activeCard = null;
    card.classList.add("leaving");
    setTimeout(() => {
      if (card.parentNode) {
        card.parentNode.removeChild(card);
      }
      processQueue();
    }, 280);
  }

  /* === Mode B: Streamlabs Chat Box (Clean, Transparent, Auto-Fade) === */
  function appendChatboxMessage(item) {
    const row = document.createElement("article");
    row.className = `chat-row type-${item.type}`;

    const authorName = item.author || "Penonton";
    row.style.setProperty("--author-color", getAuthorColor(authorName));
    if (item.tierColor) {
      row.style.setProperty("--tier-color", item.tierColor);
    }

    const content = document.createElement("div");
    content.className = "chat-content";

    const meta = document.createElement("span");
    meta.className = "chat-meta";

    const badges = buildBadges(item, "chat-badges", "chat-badge");
    if (badges.childElementCount > 0) {
      meta.appendChild(badges);
    }

    const authorEl = document.createElement("span");
    authorEl.className = "chat-author";
    authorEl.textContent = authorName;
    meta.appendChild(authorEl);

    if (item.amount) {
      const amountEl = document.createElement("span");
      amountEl.className = "chat-amount";
      amountEl.textContent = item.amount;
      meta.appendChild(amountEl);
    }

    content.appendChild(meta);

    const messageText = resolveChatMessageText(item);
    if (messageText) {
      const textEl = document.createElement("span");
      textEl.className = "chat-text";
      textEl.textContent = messageText;
      content.appendChild(textEl);
    }

    row.appendChild(content);
    chatboxContainer.appendChild(row);

    while (chatboxContainer.children.length > maxChatMessages) {
      chatboxContainer.removeChild(chatboxContainer.firstElementChild);
    }

    chatboxContainer.scrollTop = chatboxContainer.scrollHeight;

    if (chatFadeMs > 0) {
      setTimeout(() => {
        if (!row.parentNode) return;
        row.classList.add("leaving");
        setTimeout(() => {
          if (row.parentNode) row.parentNode.removeChild(row);
        }, 500);
      }, chatFadeMs);
    }
  }

  function resolveChatMessageText(item) {
    if (item.message) return item.message;
    if (item.type === "membership") return "Baru saja bergabung sebagai Member!";
    if (item.type === "supersticker") return "Mengirim Super Sticker!";
    return "";
  }

  /* === Mode C: Kerangka Placeholder === */
  function renderModeC(item) {
    modeCContainer.innerHTML = "";

    const box = document.createElement("div");
    box.className = "mode-c-placeholder";

    const tag = document.createElement("span");
    tag.className = "mode-c-tag";
    tag.textContent = "Mode C — Placeholder";
    box.appendChild(tag);

    const info = document.createElement("p");
    info.textContent = "Kerangka Mode C aktif dan siap dikustomisasi.";
    box.appendChild(info);

    if (item) {
      const preview = document.createElement("div");
      preview.className = "mode-c-preview";
      const author = item.author || "Penonton";
      const msg = resolveChatMessageText(item) || item.amount || "";
      preview.textContent = `[${item.type}] ${author}${msg ? ": " + msg : ""}`;
      box.appendChild(preview);
    }

    modeCContainer.appendChild(box);
  }

  /* === Shared Helpers === */
  let cachedVoices = [];
  let speakDelayTimer = null;
  let lastPendingText = "";
  let unlockBanner = null;
  let activeUtterance = null;
  let activeAudio = null;

  function stopAllTts() {
    if (speakDelayTimer) {
      clearTimeout(speakDelayTimer);
      speakDelayTimer = null;
    }
    if (activeAudio) {
      try {
        activeAudio.pause();
        activeAudio.src = "";
      } catch (_) {}
      activeAudio = null;
    }
    if ("speechSynthesis" in window) {
      window.speechSynthesis.cancel();
    }
    activeUtterance = null;
  }

  function loadVoices() {
    if (!("speechSynthesis" in window)) return;
    const list = window.speechSynthesis.getVoices();
    if (list && list.length > 0) {
      cachedVoices = list;
    }
  }
  if ("speechSynthesis" in window) {
    loadVoices();
    if ("onvoiceschanged" in window.speechSynthesis) {
      window.speechSynthesis.onvoiceschanged = loadVoices;
    }
  }

  function showTtsUnlockPrompt() {
    if (unlockBanner) return;
    const btn = document.createElement("button");
    btn.type = "button";
    btn.textContent = "Klik halaman ini untuk aktifkan suara TTS";
    btn.style.cssText = [
      "position:fixed",
      "right:16px",
      "bottom:16px",
      "z-index:9999",
      "padding:8px 12px",
      "font-family:inherit",
      "font-size:12px",
      "font-weight:800",
      "background:#faae2b",
      "color:#18181b",
      "border:3px solid #18181b",
      "border-radius:10px",
      "box-shadow:3px 3px 0 #18181b",
      "cursor:pointer"
    ].join(";");
    btn.addEventListener("click", () => {
      unlockTts();
    });
    document.body.appendChild(btn);
    unlockBanner = btn;
  }

  function hideTtsUnlockPrompt() {
    if (unlockBanner && unlockBanner.parentNode) {
      unlockBanner.parentNode.removeChild(unlockBanner);
    }
    unlockBanner = null;
  }

  function unlockTts() {
    hideTtsUnlockPrompt();
    if (!("speechSynthesis" in window)) return;
    try {
      window.speechSynthesis.resume();
      if (lastPendingText) {
        const text = lastPendingText;
        lastPendingText = "";
        speakText(text);
      }
    } catch (err) {
      console.warn("TTS unlock failed:", err);
    }
  }

  window.addEventListener("pointerdown", () => {
    if (unlockBanner) unlockTts();
  });

  function speakWithBackendAudio(text) {
    stopAllTts();
    const audio = new Audio(`/api/tts?text=${encodeURIComponent(text)}`);
    audio.volume = ttsVolume;
    activeAudio = audio;

    audio.onended = () => {
      if (activeAudio === audio) activeAudio = null;
    };
    audio.onerror = () => {
      if (activeAudio === audio) activeAudio = null;
      console.warn("Backend TTS audio failed to load");
    };

    const p = audio.play();
    if (p && typeof p.catch === "function") {
      p.catch((err) => {
        console.warn("Audio TTS playback blocked:", err);
        if (err && err.name === "NotAllowedError") {
          lastPendingText = text;
          showTtsUnlockPrompt();
        }
      });
    }
  }

  function speakText(text) {
    if (!text) return;
    if ("speechSynthesis" in window) {
      if (cachedVoices.length === 0) loadVoices();
      if (cachedVoices.length > 0) {
        const utter = new SpeechSynthesisUtterance(text);
        activeUtterance = utter;
        utter.rate = 1.0;
        utter.volume = ttsVolume;

        const idVoice = cachedVoices.find((v) => v.lang.toLowerCase().startsWith("id"));
        if (idVoice) {
          utter.voice = idVoice;
          utter.lang = idVoice.lang;
        } else {
          utter.voice = cachedVoices[0];
          utter.lang = cachedVoices[0].lang;
        }

        utter.onend = () => {
          if (activeUtterance === utter) activeUtterance = null;
        };

        utter.onerror = (e) => {
          console.warn("TTS error:", e.error);
          if (activeUtterance === utter) activeUtterance = null;
          if (e.error === "not-allowed") {
            lastPendingText = text;
            showTtsUnlockPrompt();
          } else {
            speakWithBackendAudio(text);
          }
        };

        try {
          window.speechSynthesis.resume();
          window.speechSynthesis.speak(utter);
          return;
        } catch (err) {
          console.warn("TTS speak failed, falling back to backend audio:", err);
        }
      }
    }
    speakWithBackendAudio(text);
  }

  function speakAlert(item) {
    if (!isTtsEnabled() || ttsVolume <= 0) return;

    const cleanAuthor = (item.author || "Penonton").replace(/_/g, " ");
    const parts = [];
    if (item.type === "superchat" && item.amount) {
      parts.push(`${cleanAuthor} mengirim super chat ${item.amount}.`);
    } else if (item.type === "membership") {
      parts.push(`${cleanAuthor}.`);
    } else {
      parts.push(`${cleanAuthor} berkata.`);
    }
    if (item.message) {
      parts.push(item.message);
    }

    const text = parts.join(" ");
    if (speakDelayTimer) {
      clearTimeout(speakDelayTimer);
      speakDelayTimer = null;
    }

    if ("speechSynthesis" in window && (window.speechSynthesis.speaking || window.speechSynthesis.pending)) {
      window.speechSynthesis.cancel();
      speakDelayTimer = setTimeout(() => speakText(text), 60);
    } else {
      speakText(text);
    }
  }

  function createAvatarElement(item, imgClass, fallbackClass) {
    if (item.authorAvatar) {
      const img = document.createElement("img");
      img.className = imgClass;
      img.src = item.authorAvatar;
      img.alt = item.author || "User";
      img.onerror = () => {
        img.replaceWith(createAvatarFallback(item.author, fallbackClass));
      };
      return img;
    }
    return createAvatarFallback(item.author, fallbackClass);
  }

  function createAvatarFallback(name, className) {
    const el = document.createElement("div");
    el.className = className;
    el.textContent = (name || "?").trim().charAt(0).toUpperCase();
    return el;
  }

  function buildBadges(item, wrapperClass, badgeClass) {
    const wrap = document.createElement("div");
    wrap.className = wrapperClass;
    if (item.isOwner) wrap.appendChild(createBadge("OWNER", `${badgeClass} owner`));
    if (item.isModerator) wrap.appendChild(createBadge("MOD", `${badgeClass} mod`));
    if (item.isMember) wrap.appendChild(createBadge("MEMBER", `${badgeClass} member`));
    if (item.type === "superchat") wrap.appendChild(createBadge("SUPER CHAT", `${badgeClass} superchat`));
    if (item.type === "supersticker") wrap.appendChild(createBadge("STICKER", `${badgeClass} supersticker`));
    return wrap;
  }

  function createBadge(text, className) {
    const span = document.createElement("span");
    span.className = className;
    span.textContent = text;
    return span;
  }

  function getAuthorColor(name) {
    let hash = 0;
    for (let i = 0; i < name.length; i++) {
      hash = (hash * 31 + name.charCodeAt(i)) >>> 0;
    }
    return AUTHOR_COLORS[hash % AUTHOR_COLORS.length];
  }

  applyMode(currentMode);
  syncModeFromServer();
  connectWS();
})();
