// Wi-Fi tab: the connection now, the saved networks (order = priority), a
// scan to add one. Save rewrites wpa_supplicant.conf and reloads it; Connect
// joins one saved network now (the list and its order stay).
(() => {
  "use strict";
  const $ = (id) => document.getElementById(id);
  const api = (...a) => window.lapcam.api(...a);
  let data = null;   // {current, networks, sd_copy}
  let edit = null;   // networks being edited [{ssid, priority, open, has_psk, psk?}]
  let scan = null;   // [{ssid, signal_dbm, secure}]
  let confirmSave = null;
  let saving = false;
  let confirmConnect = null; // {ssid, timer}: "Connect" was tapped once
  let switching = null;      // the SSID the camera was told to join
  let recheck = [];          // timers that look again after a switch

  function setMsg(text, isError) { const el = $("wifi-msg"); el.textContent = text || ""; el.className = "msg" + (isError ? " error" : ""); }

  async function load() {
    try {
      data = await api("/api/wifi");
      edit = data.networks.map((n) => Object.assign({}, n));
      render();
    } catch (err) { setMsg(err.message, true); }
  }

  function render() {
    const c = data.current || {};
    $("wifi-current").textContent = c.ssid ? `${c.ssid} · ${c.rssi_dbm != null ? c.rssi_dbm + " dBm · " : ""}${c.ip || "no IP yet"}` : `not connected (${c.state || "unknown"})`;
    const list = $("wifi-list");
    list.innerHTML = "";
    // highest priority first; equal priority keeps the file's order
    const order = edit.map((n, i) => ({ n, i })).sort((a, b) => (b.n.priority - a.n.priority) || (a.i - b.i));
    order.forEach(({ n, i }, pos) => {
      const row = document.createElement("div"); row.className = "wifi-row";
      const name = document.createElement("span"); name.className = "rec-name";
      name.textContent = n.ssid + (n.ssid === c.ssid ? "  ✓ connected" : "") + (n.open ? "  (open)" : "");
      const up = document.createElement("button"); up.textContent = "▲"; up.title = "Try this one first"; up.disabled = pos === 0;
      up.addEventListener("click", () => {
        // move to the top, then renumber everyone 0..N-1 from the bottom so
        // priorities never grow past the server's limit
        const rest = order.map((o) => o.n).filter((x) => x !== n);
        const all = [n, ...rest];
        all.forEach((x, idx) => { x.priority = all.length - 1 - idx; });
        render();
      });
      const del = document.createElement("button"); del.className = "danger"; del.textContent = "Remove";
      del.addEventListener("click", () => { edit.splice(i, 1); render(); });
      // join this one now: only for a network the camera has saved, and not
      // the one it is on
      const con = document.createElement("button");
      const saved = data.networks.some((x) => x.ssid === n.ssid);
      const armed = confirmConnect && confirmConnect.ssid === n.ssid;
      con.textContent = switching === n.ssid ? "Switching…" : armed ? "Tap again" : "Connect";
      con.className = armed ? "confirm" : "";
      con.disabled = !saved || !!data.ap_mode || !!switching || saving || (n.ssid === c.ssid && c.state === "COMPLETED");
      con.title = !saved ? "Save the list first" : data.ap_mode ? "Not while the camera is an access point" : "Join this network now";
      con.addEventListener("click", () => connect(n.ssid));
      row.append(name, con, up, del);
      list.appendChild(row);
    });
    if (!edit.length) { const p = document.createElement("p"); p.className = "help"; p.textContent = data.empty_ok ? "No networks: saved like this, the camera starts as an access point named like it (http://100.64.1.1/)." : "No networks. Add one below before saving."; list.appendChild(p); }

    const changed = JSON.stringify(edit) !== JSON.stringify(data.networks);
    const removesCurrent = c.ssid && data.networks.some((n) => n.ssid === c.ssid) && !edit.some((n) => n.ssid === c.ssid);
    const save = $("wifi-save");
    save.disabled = saving || !changed;
    save.textContent = saving ? "Saving…" : confirmSave ? (removesCurrent ? "Tap again: this removes the network you are on" : "Tap again to save") : (changed ? "Save and apply" : "No changes");
    save.className = "primary" + (confirmSave && !saving ? " confirm" : "");
    $("wifi-sdnote").textContent = (data.sd_copy ? "The SD card's wpa_supplicant.conf is updated too. " : "") + (data.ap_mode ? "Access point mode: the list is saved now and used once the camera leaves it (hold the button 5 s again, or reboot)." : "");
    if (data.note) setMsg(data.note, true);
    $("wifi-scan").disabled = !!data.ap_mode;
    $("wifi-scan").title = data.ap_mode ? "No scan while the camera is an access point" : "";

    const sl = $("wifi-scan-list");
    sl.innerHTML = "";
    (scan || []).forEach((s) => {
      const b = document.createElement("button");
      b.className = "chipbtn";
      b.textContent = `${s.ssid}  ${s.signal_dbm} dBm${s.secure ? "" : " (open)"}`;
      b.addEventListener("click", () => { $("wifi-ssid").value = s.ssid; $("wifi-open").checked = !s.secure; $("wifi-psk").value = ""; $("wifi-psk").disabled = !s.secure; $("wifi-psk").focus(); });
      sl.appendChild(b);
    });
  }

  async function connect(ssid) {
    if (!confirmConnect || confirmConnect.ssid !== ssid) {
      if (confirmConnect) clearTimeout(confirmConnect.timer);
      confirmConnect = { ssid, timer: setTimeout(() => { confirmConnect = null; render(); }, 3000) };
      setMsg(`Tap again to join ${ssid} now. If this device is not on that network too, the page stops answering until you open the camera there.`);
      render();
      return;
    }
    clearTimeout(confirmConnect.timer); confirmConnect = null;
    switching = ssid;
    render();
    try {
      const r = await api("/api/wifi/connect", { ssid });
      if (r.already) { switching = null; setMsg(`The camera is on ${ssid} already.`); await load(); return; }
      setMsg(`Switching to ${ssid}… If it does not connect within ${r.wait_s} s, the camera goes back to its usual choice.`);
      // look again while it switches and once after the time it gets; a
      // look that fails (the camera left this Wi-Fi) is not an error to show
      recheck.forEach(clearTimeout);
      const look = async (last) => {
        try {
          const d = await api("/api/wifi");
          data = d;
          const cur = d.current || {};
          if (cur.ssid === ssid && cur.state === "COMPLETED") { switching = null; recheck.forEach(clearTimeout); setMsg(`Connected to ${ssid}.`); }
          else if (d.note || last) { switching = null; setMsg(d.note || `Not on ${ssid}.`, true); }
          render();
        } catch (err) { if (last) { switching = null; setMsg(`The camera does not answer here: it is probably on ${ssid} now. Open it from that network.`); render(); } }
      };
      recheck = [5, 10, 20].map((s) => setTimeout(() => look(false), s * 1000));
      recheck.push(setTimeout(() => look(true), (r.wait_s + 5) * 1000));
    } catch (err) { switching = null; setMsg(err.message, true); render(); }
  }

  $("wifi-scan").addEventListener("click", async () => {
    const b = $("wifi-scan"); b.disabled = true; b.textContent = "Scanning…";
    try { scan = (await api("/api/wifi/scan")).networks; setMsg(scan.length ? "" : "Nothing found. Try again."); }
    catch (err) { setMsg(err.message, true); }
    b.disabled = false; b.textContent = "Scan";
    render();
  });
  $("wifi-open").addEventListener("change", () => { $("wifi-psk").disabled = $("wifi-open").checked; });

  $("wifi-add").addEventListener("click", () => {
    const ssid = $("wifi-ssid").value.trim(), psk = $("wifi-psk").value, open = $("wifi-open").checked;
    if (!ssid) { setMsg("Type or pick a network name.", true); return; }
    if (!open && psk.length < 8) { setMsg("The password needs 8 to 63 characters.", true); return; }
    const existing = edit.find((n) => n.ssid === ssid);
    if (existing) { existing.open = open; if (!open) existing.psk = psk; existing.has_psk = !open; setMsg(`Updated ${ssid}.`); }
    else { edit.push({ ssid, priority: 0, open, has_psk: !open, psk: open ? undefined : psk }); setMsg(`Added ${ssid}. Save to apply.`); }
    $("wifi-ssid").value = ""; $("wifi-psk").value = ""; $("wifi-open").checked = false; $("wifi-psk").disabled = false;
    render();
  });

  $("wifi-save").addEventListener("click", async () => {
    if (!confirmSave) {
      confirmSave = setTimeout(() => { confirmSave = null; render(); }, 3000);
      render();
      return;
    }
    clearTimeout(confirmSave); confirmSave = null;
    saving = true;
    setMsg("Saving…");
    render();
    try {
      const r = await api("/api/wifi/networks", { networks: edit.map((n) => ({ ssid: n.ssid, priority: n.priority, open: !!n.open, psk: n.psk || undefined })) });
      saving = false;
      setMsg(r.applied ? "Saved. The camera reloaded its network list."
        : r.empty && r.ap_mode ? "Saved. No network is left: the camera stays an access point, also after a restart, until one is added here."
        : r.empty ? "Saved. No network is left: the camera stays on this Wi-Fi until it restarts or its button is held 5 s; from then on it is an access point named like the camera (http://100.64.1.1/)."
        : "Saved. The camera is an access point now; it joins these networks when you hold its button 5 s again, or after a reboot (Camera tab, bottom).");
      await load();
    } catch (err) { saving = false; setMsg(err.message, true); render(); }
  });

  window.wifiTab = { open() { scan = null; load(); }, close() { recheck.forEach(clearTimeout); recheck = []; switching = null; } };
})();
