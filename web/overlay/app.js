(() => {
  const params = new URLSearchParams(window.location.search);
  const displayDurationMs = Math.max(2000, Number(params.get("duration")) || 6000);
  const position = params.get("position") || "bottom";

  let ttsEnabled = params.get("tts") !== "0";
  const stage = document.getElementById("stage");
  const container = document.getElementById("alert-container");

  if (position === "top") stage.classList.add("pos-top");
  if (position === "center") stage.classList.add("pos-center");

  const queue = [];
  let isShowing = false;
  let activeTimer = null;
  let activeCard = null;
  let reconnectDelay = 1000;

  function connectWS() {
    const proto = window.location.protocol === "https:" ? "wss:" : "ws:";
    const ws = new WebSocket(`${proto}//${window.location.host}/ws`);

    ws.onopen = () => {
      reconnectDelay = 1000;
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
      if (ev.action === "skip") {
        dismissCurrent();
      } else if (ev.action === "clear") {
        queue.length = 0;
        dismissCurrent();
      } else if (ev.action === "tts_toggle") {
        if (typeof ev.enabled === "boolean") {
          ttsEnabled = ev.enabled;
        } else {
          ttsEnabled = !ttsEnabled;
        }
        if (!ttsEnabled && "speechSynthesis" in window) {
          window.speechSynthesis.cancel();
        }
      }
      return;
    }

    if (["chat", "superchat", "supersticker", "membership"].includes(ev.type)) {
      queue.push(ev);
      if (!isShowing) {
        processQueue();
      }
    }
  }

  function processQueue() {
    if (queue.length === 0) {
      isShowing = false;
      return;
    }
    isShowing = true;
    const item = queue.shift();
    renderAlert(item);
  }

  function renderAlert(item) {
    container.innerHTML = "";

    const card = document.createElement("article");
    card.className = `alert-card type-${item.type}`;
    if (item.tierColor) {
      card.style.setProperty("--tier-color", item.tierColor);
    }

    const header = document.createElement("header");
    header.className = "alert-header";

    const authorWrap = document.createElement("div");
    authorWrap.className = "author-wrap";

    if (item.authorAvatar) {
      const img = document.createElement("img");
      img.className = "avatar";
      img.src = item.authorAvatar;
      img.alt = item.author || "User";
      img.onerror = () => {
        img.replaceWith(createAvatarFallback(item.author));
      };
      authorWrap.appendChild(img);
    } else {
      authorWrap.appendChild(createAvatarFallback(item.author));
    }

    const meta = document.createElement("div");
    meta.className = "author-meta";

    const nameEl = document.createElement("div");
    nameEl.className = "author-name";
    nameEl.textContent = item.author || "Penonton";
    meta.appendChild(nameEl);

    const badgesEl = document.createElement("div");
    badgesEl.className = "badges";
    if (item.isOwner) badgesEl.appendChild(createBadge("OWNER", "owner"));
    if (item.isModerator) badgesEl.appendChild(createBadge("MOD", "mod"));
    if (item.isMember) badgesEl.appendChild(createBadge("MEMBER", "member"));
    if (item.type === "superchat") badgesEl.appendChild(createBadge("SUPER CHAT", ""));
    if (item.type === "supersticker") badgesEl.appendChild(createBadge("STICKER", ""));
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

    container.appendChild(card);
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
    if ("speechSynthesis" in window) {
      window.speechSynthesis.cancel();
    }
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

  function speakAlert(item) {
    if (!ttsEnabled || !("speechSynthesis" in window)) return;

    const parts = [];
    if (item.type === "superchat" && item.amount) {
      parts.push(`${item.author} mengirim super chat ${item.amount}.`);
    } else if (item.type === "membership") {
      parts.push(`${item.author}.`);
    } else {
      parts.push(`${item.author} berkata.`);
    }
    if (item.message) {
      parts.push(item.message);
    }

    const utter = new SpeechSynthesisUtterance(parts.join(" "));
    utter.lang = "id-ID";
    utter.rate = 1.02;

    const voices = window.speechSynthesis.getVoices();
    const idVoice = voices.find((v) => v.lang.toLowerCase().startsWith("id"));
    if (idVoice) {
      utter.voice = idVoice;
    }

    window.speechSynthesis.cancel();
    window.speechSynthesis.speak(utter);
  }

  function createAvatarFallback(name) {
    const el = document.createElement("div");
    el.className = "avatar-fallback";
    el.textContent = (name || "?").trim().charAt(0).toUpperCase();
    return el;
  }

  function createBadge(text, extraClass) {
    const span = document.createElement("span");
    span.className = extraClass ? `badge ${extraClass}` : "badge";
    span.textContent = text;
    return span;
  }

  connectWS();
})();
