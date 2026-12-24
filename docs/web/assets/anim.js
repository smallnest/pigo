/* pigo site — interactive motion engine (zero-build, zero-dependency)
 *
 * Inspired by https://tcosta.com/impermanence/:
 *   1. HeroArcade       — layered glow, drifting Go/CLI glyphs, and a playable
 *                         breakout orb that strikes the hero h1 letters and lets
 *                         them reform gracefully (with opt-in muted Web Audio).
 *   2. PassingRibbon    — masked horizontal ribbon of terminal tokens that softly
 *                         repel the pointer and burst/reform in slow motion on click.
 *   3. LoopScrubber     — interactive 5-stage Agent Loop SVG + 41-tick scrubber
 *                         paired with a live bilingual telemetry panel.
 *   4. SiteChoreography — reading progress hairline, scroll reveals, terminal line
 *                         staggers, cursor spotlight, copy micro-sparks, TOC spy.
 *
 * Honors prefers-reduced-motion: keeps all content visible with zero rAF loops.
 * Respects i18n.js (`pigo:lang`) and light/dark theme (`data-theme`).
 */
(function () {
  "use strict";

  var REDUCE = !!(
    window.matchMedia &&
    window.matchMedia("(prefers-reduced-motion: reduce)").matches
  );

  var SVG_NS = "http://www.w3.org/2000/svg";

  /* ---------------- 1. Shared Runtime & Palette ---------------- */

  var themeListeners = [];
  var visibilityListeners = [];

  function currentLang() {
    if (window.PIGO_LANG === "en" || window.PIGO_LANG === "zh") {
      return window.PIGO_LANG;
    }
    var htmlLang = (document.documentElement.getAttribute("lang") || "").toLowerCase();
    return htmlLang.indexOf("zh") === 0 ? "zh" : "en";
  }

  function isDark() {
    return document.documentElement.getAttribute("data-theme") === "dark";
  }

  function getPalette() {
    if (isDark()) {
      return {
        dark: true,
        accent: [224, 138, 95],
        accentHex: "#e08a5f",
        ink: [242, 237, 226],
        muted: [184, 176, 161],
        faint: [133, 126, 112],
        glowInner: "rgba(224, 138, 95, 0.22)",
        glowOuter: "rgba(224, 138, 95, 0.0)",
        paddle: "rgba(242, 237, 226, 0.85)",
        orb: "#f0b182",
        trail: [224, 138, 95],
        particles: ["#e08a5f", "#f0b182", "#f2ede2", "#d9a066"],
        glyphAlpha: 0.16,
        tokenColor: "rgba(242, 237, 226, 0.72)",
        tokenAccent: "rgba(224, 138, 95, 0.92)"
      };
    }
    return {
      dark: false,
      accent: [193, 95, 60],
      accentHex: "#c15f3c",
      ink: [38, 37, 30],
      muted: [80, 79, 73],
      faint: [138, 133, 124],
      glowInner: "rgba(193, 95, 60, 0.16)",
      glowOuter: "rgba(193, 95, 60, 0.0)",
      paddle: "rgba(38, 37, 30, 0.82)",
      orb: "#c15f3c",
      trail: [193, 95, 60],
      particles: ["#c15f3c", "#d9825b", "#26251e", "#d9a066"],
      glyphAlpha: 0.13,
      tokenColor: "rgba(38, 37, 30, 0.68)",
      tokenAccent: "rgba(193, 95, 60, 0.92)"
    };
  }

  function rgba(rgb, a) {
    return "rgba(" + rgb[0] + "," + rgb[1] + "," + rgb[2] + "," + a + ")";
  }

  function setupCanvas(canvas) {
    var rect = canvas.getBoundingClientRect();
    var w = Math.max(1, Math.round(rect.width));
    var h = Math.max(1, Math.round(rect.height));
    var dpr = Math.min(window.devicePixelRatio || 1, 2);
    if (canvas.width !== w * dpr || canvas.height !== h * dpr) {
      canvas.width = w * dpr;
      canvas.height = h * dpr;
    }
    var ctx = canvas.getContext("2d");
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    return { ctx: ctx, w: w, h: h, dpr: dpr };
  }

  function clamp(v, lo, hi) {
    return v < lo ? lo : v > hi ? hi : v;
  }

  function watchThemeAndVisibility() {
    if ("MutationObserver" in window) {
      var mo = new MutationObserver(function () {
        var pal = getPalette();
        for (var i = 0; i < themeListeners.length; i++) {
          themeListeners[i](pal);
        }
      });
      mo.observe(document.documentElement, {
        attributes: true,
        attributeFilter: ["data-theme"]
      });
    }
    document.addEventListener("visibilitychange", function () {
      var hidden = document.hidden;
      for (var i = 0; i < visibilityListeners.length; i++) {
        visibilityListeners[i](hidden);
      }
    });
  }

  /* ---------------- 2. Opt-in Web Audio Synth ---------------- */

  var SynthAudio = (function () {
    var ctx = null;
    var enabled = false;
    var scale = [523.25, 587.33, 659.25, 783.99, 880.0, 1046.5, 1174.66, 1318.51];
    var step = 0;

    function ensureCtx() {
      if (!ctx) {
        var AC = window.AudioContext || window.webkitAudioContext;
        if (!AC) return null;
        try { ctx = new AC(); } catch (e) { return null; }
      }
      if (ctx.state === "suspended" && ctx.resume) {
        ctx.resume().catch(function () {});
      }
      return ctx;
    }

    function playTone(freq, dur, gainPeak, type) {
      if (!enabled) return;
      var c = ensureCtx();
      if (!c) return;
      var now = c.currentTime;
      var osc = c.createOscillator();
      var gain = c.createGain();
      osc.type = type || "triangle";
      osc.frequency.setValueAtTime(freq, now);
      gain.gain.setValueAtTime(0.0001, now);
      gain.gain.exponentialRampToValueAtTime(gainPeak, now + 0.008);
      gain.gain.exponentialRampToValueAtTime(0.0001, now + dur);
      osc.connect(gain);
      gain.connect(c.destination);
      osc.start(now);
      osc.stop(now + dur + 0.02);
    }

    return {
      isEnabled: function () { return enabled; },
      toggle: function () {
        enabled = !enabled;
        if (enabled) {
          ensureCtx();
          playTone(scale[2], 0.16, 0.04, "sine");
        }
        return enabled;
      },
      brick: function () {
        var freq = scale[step % scale.length];
        step++;
        playTone(freq, 0.19, 0.055, "triangle");
      },
      paddle: function () {
        playTone(196.0, 0.12, 0.04, "sine");
      },
      blast: function () {
        playTone(261.63, 0.42, 0.04, "sine");
        playTone(392.0, 0.46, 0.032, "triangle");
        playTone(659.25, 0.5, 0.024, "sine");
      }
    };
  })();

  /* ---------------- 3. HeroArcade ---------------- */

  function initHeroArcade() {
    var stage = document.querySelector("[data-hero-stage]");
    if (!stage) return;

    var h1 = stage.querySelector("h1");
    var glowCanvas = stage.querySelector("canvas[data-glow]");
    var driftCanvas = stage.querySelector("canvas[data-drift]");
    var playCanvas = stage.querySelector("canvas[data-play]");
    var hitsEl = stage.querySelector("[data-hud-hits]");
    var playBtn = stage.querySelector("[data-hud-play]");
    var soundBtn = stage.querySelector("[data-hud-sound]");
    var resetBtn = stage.querySelector("[data-hud-reset]");

    if (REDUCE) {
      stage.setAttribute("data-plain", "");
      return;
    }

    var pal = getPalette();
    var bricks = [];
    var brickRects = [];
    var reformTimers = new Map();
    var hitCount = 0;
    var mode = "intro"; // intro | autopilot | manual | paused
    var inView = true;
    var tabHidden = document.hidden;
    var rafId = null;
    var lastTs = 0;
    var glowTime = 0;
    var lastPointerMove = 0;
    var pointerX = 0;
    var pointerY = 0;
    var pointerInside = false;

    var stageSize = { w: 1, h: 1 };
    var glowInfo = null;
    var driftInfo = null;
    var playInfo = null;

    var GLYPHS = [
      "𝛑", "go", "{}", ":=", "func", "edit", "grep",
      "✓", "→", "|", "/fork", "AST", "LSP", "bash", "test"
    ];
    var driftItems = [];

    var paddle = { x: 0, w: 96, h: 6, y: 0, targetX: 0 };
    var orb = { x: 0, y: 0, vx: 155, vy: -240, r: 5.5, trail: [] };
    var particles = [];
    var rings = [];

    function syncHudLabels() {
      var zh = currentLang() === "zh";
      if (playBtn) {
        var paused = mode === "paused";
        playBtn.setAttribute("aria-pressed", paused ? "true" : "false");
        playBtn.textContent = paused
          ? (zh ? "继续" : "Resume")
          : (zh ? "暂停" : "Pause");
      }
      if (soundBtn) {
        var on = SynthAudio.isEnabled();
        soundBtn.setAttribute("aria-pressed", on ? "true" : "false");
        soundBtn.textContent = on ? "🔊" : "🔇";
        soundBtn.setAttribute(
          "aria-label",
          zh ? (on ? "关闭音效" : "开启音效") : (on ? "Mute sound" : "Enable sound")
        );
      }
      if (resetBtn) {
        resetBtn.textContent = zh ? "重置" : "Reset";
      }
      if (hitsEl) {
        hitsEl.textContent = "✦ " + hitCount;
      }
    }

    function clearReformTimers() {
      reformTimers.forEach(function (id) { clearTimeout(id); });
      reformTimers.clear();
    }

    function wrapBricks() {
      if (!h1) return;
      clearReformTimers();
      var plainText = (h1.textContent || "").replace(/\s+/g, " ").trim();
      h1.setAttribute("aria-label", plainText);
      bricks = [];

      var frag = document.createDocumentFragment();
      function walk(src, dst) {
        var kids = src.childNodes;
        for (var i = 0; i < kids.length; i++) {
          var n = kids[i];
          if (n.nodeType === 3) {
            var text = n.nodeValue || "";
            for (var j = 0; j < text.length; j++) {
              var ch = text.charAt(j);
              var s = document.createElement("span");
              s.setAttribute("data-brick", "");
              s.setAttribute("aria-hidden", "true");
              if (ch === " " || ch === "\t" || ch === "\n") {
                s.className = "brick-space";
                s.textContent = "\u00a0";
                s.setAttribute("data-space", "1");
              } else {
                s.textContent = ch;
                bricks.push(s);
              }
              dst.appendChild(s);
            }
          } else if (n.nodeType === 1) {
            var clone = n.cloneNode(false);
            dst.appendChild(clone);
            walk(n, clone);
          }
        }
      }
      walk(h1, frag);
      h1.innerHTML = "";
      h1.appendChild(frag);
    }

    function measureBricks() {
      var sr = stage.getBoundingClientRect();
      stageSize.w = Math.max(1, sr.width);
      stageSize.h = Math.max(1, sr.height);
      brickRects = [];
      for (var i = 0; i < bricks.length; i++) {
        var el = bricks[i];
        var r = el.getBoundingClientRect();
        brickRects.push({
          el: el,
          x: r.left - sr.left,
          y: r.top - sr.top,
          w: r.width,
          h: r.height
        });
      }
      paddle.w = clamp(stageSize.w * 0.11, 74, 118);
      paddle.y = stageSize.w <= 520 ? stageSize.h - 76 : stageSize.h - 46;
      if (paddle.x === 0) {
        paddle.x = stageSize.w * 0.5;
        paddle.targetX = paddle.x;
      } else {
        paddle.x = clamp(paddle.x, paddle.w / 2 + 12, stageSize.w - paddle.w / 2 - 12);
      }
    }

    function resizeAll() {
      if (glowCanvas) glowInfo = setupCanvas(glowCanvas);
      if (driftCanvas) driftInfo = setupCanvas(driftCanvas);
      if (playCanvas) playInfo = setupCanvas(playCanvas);
      measureBricks();
    }

    function seedDrift() {
      driftItems = [];
      var count = stageSize.w < 600 ? 16 : 26;
      for (var i = 0; i < count; i++) {
        driftItems.push({
          glyph: GLYPHS[i % GLYPHS.length],
          x: Math.random() * stageSize.w,
          y: Math.random() * stageSize.h,
          vx: (Math.random() - 0.5) * 14,
          vy: -(8 + Math.random() * 14),
          size: 11 + Math.random() * 9,
          phase: Math.random() * Math.PI * 2,
          depth: 0.4 + Math.random() * 0.8
        });
      }
    }

    function resetOrb() {
      orb.x = clamp(paddle.x, 40, Math.max(40, stageSize.w - 40));
      orb.y = Math.max(60, paddle.y - 26);
      var angle = (Math.random() - 0.5) * 0.85;
      var speed = 265;
      orb.vx = Math.sin(angle) * speed;
      orb.vy = -Math.cos(angle) * speed;
      orb.trail = [];
    }

    function spawnBurst(x, y, count) {
      for (var i = 0; i < count; i++) {
        var ang = Math.random() * Math.PI * 2;
        var spd = 40 + Math.random() * 150;
        particles.push({
          x: x,
          y: y,
          vx: Math.cos(ang) * spd,
          vy: Math.sin(ang) * spd,
          r: 1.5 + Math.random() * 2.2,
          life: 0,
          maxLife: 0.35 + Math.random() * 0.35,
          color: pal.particles[i % pal.particles.length]
        });
      }
      rings.push({ x: x, y: y, r: 4, maxR: 38, life: 0, maxLife: 0.42 });
    }

    function strikeBrick(b) {
      if (b.el.hasAttribute("data-gone")) return;
      b.el.setAttribute("data-gone", "");
      hitCount++;
      if (hitsEl) hitsEl.textContent = "✦ " + hitCount;
      spawnBurst(b.x + b.w * 0.5, b.y + b.h * 0.5, 11);
      SynthAudio.brick();
      var prev = reformTimers.get(b.el);
      if (prev) clearTimeout(prev);
      var tid = setTimeout(function () {
        b.el.removeAttribute("data-gone");
        reformTimers.delete(b.el);
      }, 2200);
      reformTimers.set(b.el, tid);
    }

    function runIntro() {
      var targets = stage.querySelectorAll(
        ".hero-badge, p.lead, .hero-cta, .hero-cmd"
      );
      for (var i = 0; i < targets.length; i++) {
        var el = targets[i];
        if (el.animate) {
          el.animate(
            [
              { opacity: 0, transform: "translateY(12px)" },
              { opacity: 1, transform: "translateY(0)" }
            ],
            {
              duration: 560,
              delay: 80 + i * 75,
              easing: "cubic-bezier(.22,1,.36,1)",
              fill: "both"
            }
          );
        }
      }
      for (var j = 0; j < bricks.length; j++) {
        if (bricks[j].animate) {
          bricks[j].animate(
            [{ opacity: 0 }, { opacity: 1 }],
            {
              duration: 380,
              delay: 40 + j * 16,
              easing: "ease-out",
              fill: "backwards"
            }
          );
        }
      }
      setTimeout(function () {
        if (mode === "intro") mode = "autopilot";
        stage.setAttribute("data-lit", "");
        resizeAll();
        resetOrb();
        syncHudLabels();
        scheduleFrame();
      }, 460);
    }

    function stepGlow(dt) {
      if (!glowInfo) return;
      glowTime += dt;
      var ctx = glowInfo.ctx;
      var w = glowInfo.w;
      var h = glowInfo.h;
      ctx.clearRect(0, 0, w, h);

      var cx = w * 0.5 + (orb.x - w * 0.5) * 0.35 + Math.sin(glowTime * 0.7) * 28;
      var cy = h * 0.78 + Math.cos(glowTime * 0.55) * 14;
      var radius = Math.max(w * 0.42, 260) * (1 + Math.sin(glowTime * 0.9) * 0.05);

      var g = ctx.createRadialGradient(cx, cy, 0, cx, cy, radius);
      g.addColorStop(0, pal.glowInner);
      g.addColorStop(1, pal.glowOuter);
      ctx.fillStyle = g;
      ctx.fillRect(0, 0, w, h);
    }

    function stepDrift(dt) {
      if (!driftInfo) return;
      var ctx = driftInfo.ctx;
      var w = driftInfo.w;
      var h = driftInfo.h;
      ctx.clearRect(0, 0, w, h);
      ctx.textAlign = "center";
      ctx.textBaseline = "middle";

      var pxShift = pointerInside ? (pointerX - w * 0.5) * 0.025 : 0;
      var pyShift = pointerInside ? (pointerY - h * 0.5) * 0.02 : 0;

      for (var i = 0; i < driftItems.length; i++) {
        var d = driftItems[i];
        d.phase += dt * 0.9;
        d.x += (d.vx + Math.sin(d.phase) * 7) * dt;
        d.y += d.vy * dt;
        if (d.y < -28) {
          d.y = h + 24;
          d.x = Math.random() * w;
        }
        if (d.x < -30) d.x = w + 26;
        if (d.x > w + 30) d.x = -26;

        ctx.font = "500 " + d.size.toFixed(1) + 'px "SF Mono", "JetBrains Mono", Menlo, Consolas, monospace';
        ctx.fillStyle = rgba(pal.ink, pal.glyphAlpha * d.depth);
        ctx.fillText(d.glyph, d.x - pxShift * d.depth, d.y - pyShift * d.depth);
      }
    }

    function stepPlay(dt) {
      if (!playInfo) return;
      var ctx = playInfo.ctx;
      var w = playInfo.w;
      var h = playInfo.h;
      ctx.clearRect(0, 0, w, h);

      var now = performance.now();
      if (mode === "manual" && (!pointerInside || now - lastPointerMove > 3500)) {
        mode = "autopilot";
      }

      if (mode === "manual") {
        paddle.targetX = pointerX;
      } else if (mode === "autopilot") {
        // Slight organic offset so paddle return angles vary naturally
        var driftBias = Math.sin(glowTime * 0.85) * (paddle.w * 0.24);
        paddle.targetX = orb.x + driftBias;
      }

      var minPx = paddle.w * 0.5 + 14;
      var maxPx = Math.max(minPx, w - paddle.w * 0.5 - 14);
      paddle.targetX = clamp(paddle.targetX, minPx, maxPx);
      paddle.x += (paddle.targetX - paddle.x) * Math.min(1, dt * (mode === "manual" ? 18 : 6.5));

      // Move orb
      orb.x += orb.vx * dt;
      orb.y += orb.vy * dt;

      // Wall collisions
      if (orb.x - orb.r < 4) {
        orb.x = 4 + orb.r;
        orb.vx = Math.abs(orb.vx);
      } else if (orb.x + orb.r > w - 4) {
        orb.x = w - 4 - orb.r;
        orb.vx = -Math.abs(orb.vx);
      }
      if (orb.y - orb.r < 4) {
        orb.y = 4 + orb.r;
        orb.vy = Math.abs(orb.vy);
      }

      // Paddle collision (Impermanence-inspired offset * 58deg + subtle drift)
      var pTop = paddle.y - paddle.h * 0.5;
      var pLeft = paddle.x - paddle.w * 0.5;
      var pRight = paddle.x + paddle.w * 0.5;
      if (
        orb.vy > 0 &&
        orb.y + orb.r >= pTop &&
        orb.y - orb.r <= pTop + paddle.h + 4 &&
        orb.x >= pLeft - orb.r &&
        orb.x <= pRight + orb.r
      ) {
        var offset = clamp((orb.x - paddle.x) / (paddle.w * 0.5), -1, 1);
        var bounceAngle = (offset * 58 + (Math.random() - 0.5) * 6) * (Math.PI / 180);
        var speed = clamp(Math.hypot(orb.vx, orb.vy) * 1.01, 220, 340);
        orb.vx = Math.sin(bounceAngle) * speed;
        orb.vy = -Math.max(150, Math.cos(bounceAngle) * speed);
        orb.y = pTop - orb.r - 1;
        rings.push({ x: orb.x, y: pTop, r: 3, maxR: 26, life: 0, maxLife: 0.32 });
        SynthAudio.paddle();
      }

      // Soft reset if ball escapes bottom
      if (orb.y - orb.r > h + 16) {
        resetOrb();
      }

      // Brick collisions against measured h1 spans
      for (var i = 0; i < brickRects.length; i++) {
        var b = brickRects[i];
        if (b.w <= 0 || b.h <= 0 || b.el.hasAttribute("data-gone")) continue;
        var pad = 2;
        if (
          orb.x + orb.r >= b.x - pad &&
          orb.x - orb.r <= b.x + b.w + pad &&
          orb.y + orb.r >= b.y - pad &&
          orb.y - orb.r <= b.y + b.h + pad
        ) {
          var ox = Math.min(orb.x + orb.r - b.x, b.x + b.w - (orb.x - orb.r));
          var oy = Math.min(orb.y + orb.r - b.y, b.y + b.h - (orb.y - orb.r));
          if (ox < oy) {
            orb.vx = -orb.vx;
          } else {
            orb.vy = -orb.vy;
          }
          var spd = clamp(Math.hypot(orb.vx, orb.vy), 215, 345);
          var cur = Math.hypot(orb.vx, orb.vy) || 1;
          orb.vx = (orb.vx / cur) * spd;
          orb.vy = (orb.vy / cur) * spd;
          strikeBrick(b);
          break;
        }
      }

      // Trail
      orb.trail.unshift({ x: orb.x, y: orb.y });
      if (orb.trail.length > 14) orb.trail.pop();
      for (var t = orb.trail.length - 1; t >= 1; t--) {
        var p = orb.trail[t];
        var frac = 1 - t / orb.trail.length;
        ctx.beginPath();
        ctx.arc(p.x, p.y, orb.r * frac * 0.85, 0, Math.PI * 2);
        ctx.fillStyle = rgba(pal.trail, frac * 0.34);
        ctx.fill();
      }

      // Expanding rings
      for (var ri = rings.length - 1; ri >= 0; ri--) {
        var ring = rings[ri];
        ring.life += dt;
        if (ring.life >= ring.maxLife) {
          rings.splice(ri, 1);
          continue;
        }
        var rf = ring.life / ring.maxLife;
        var rr = ring.r + (ring.maxR - ring.r) * (1 - Math.pow(1 - rf, 3));
        ctx.beginPath();
        ctx.arc(ring.x, ring.y, rr, 0, Math.PI * 2);
        ctx.strokeStyle = rgba(pal.accent, (1 - rf) * 0.55);
        ctx.lineWidth = 1.5;
        ctx.stroke();
      }

      // Micro-particles
      for (var pi = particles.length - 1; pi >= 0; pi--) {
        var pt = particles[pi];
        pt.life += dt;
        if (pt.life >= pt.maxLife) {
          particles.splice(pi, 1);
          continue;
        }
        pt.x += pt.vx * dt;
        pt.y += pt.vy * dt;
        pt.vx *= 0.96;
        pt.vy += 120 * dt;
        var pf = 1 - pt.life / pt.maxLife;
        ctx.globalAlpha = pf;
        ctx.fillStyle = pt.color;
        ctx.beginPath();
        ctx.arc(pt.x, pt.y, pt.r * (0.5 + pf * 0.5), 0, Math.PI * 2);
        ctx.fill();
      }
      ctx.globalAlpha = 1;

      // Paddle
      ctx.fillStyle = pal.paddle;
      var px = paddle.x - paddle.w * 0.5;
      var py = paddle.y - paddle.h * 0.5;
      var rad = paddle.h * 0.5;
      ctx.beginPath();
      if (ctx.roundRect) {
        ctx.roundRect(px, py, paddle.w, paddle.h, rad);
      } else {
        ctx.rect(px, py, paddle.w, paddle.h);
      }
      ctx.fill();

      // Orb
      ctx.save();
      ctx.shadowColor = pal.accentHex;
      ctx.shadowBlur = 10;
      ctx.fillStyle = pal.orb;
      ctx.beginPath();
      ctx.arc(orb.x, orb.y, orb.r, 0, Math.PI * 2);
      ctx.fill();
      ctx.restore();
    }

    function tick(ts) {
      rafId = null;
      if (!inView || tabHidden || mode === "paused") return;
      if (!lastTs) lastTs = ts;
      var dt = Math.min(0.05, (ts - lastTs) / 1000);
      lastTs = ts;
      stepGlow(dt);
      stepDrift(dt);
      stepPlay(dt);
      scheduleFrame();
    }

    function scheduleFrame() {
      if (rafId !== null || !inView || tabHidden || mode === "paused") return;
      rafId = requestAnimationFrame(tick);
    }

    // Interactions
    stage.addEventListener("pointermove", function (ev) {
      var r = stage.getBoundingClientRect();
      pointerX = ev.clientX - r.left;
      pointerY = ev.clientY - r.top;
      pointerInside = true;
      lastPointerMove = performance.now();
      if (mode === "autopilot") mode = "manual";
    });
    stage.addEventListener("pointerleave", function () {
      pointerInside = false;
    });
    stage.addEventListener("click", function (ev) {
      if (
        ev.target.closest &&
        ev.target.closest("a, button, .hero-cmd, .stage-hud")
      ) {
        return;
      }
      if (mode === "paused") return;
      var r = stage.getBoundingClientRect();
      var cx = ev.clientX - r.left;
      var cy = ev.clientY - r.top;
      var dx = cx - orb.x;
      var dy = cy - orb.y;
      var dist = Math.hypot(dx, dy) || 1;
      orb.vx = clamp((dx / dist) * 265, -260, 260);
      orb.vy = clamp((dy / dist) * 265, -280, -120);
      rings.push({ x: cx, y: cy, r: 4, maxR: 46, life: 0, maxLife: 0.44 });
    });

    if (playBtn) {
      playBtn.addEventListener("click", function () {
        if (mode === "paused") {
          mode = "autopilot";
          lastTs = 0;
          scheduleFrame();
        } else {
          mode = "paused";
        }
        syncHudLabels();
      });
    }
    if (soundBtn) {
      soundBtn.addEventListener("click", function () {
        SynthAudio.toggle();
        syncHudLabels();
      });
    }
    if (resetBtn) {
      resetBtn.addEventListener("click", function () {
        clearReformTimers();
        for (var i = 0; i < bricks.length; i++) {
          bricks[i].removeAttribute("data-gone");
        }
        hitCount = 0;
        particles = [];
        rings = [];
        resetOrb();
        syncHudLabels();
      });
    }

    themeListeners.push(function (nextPal) {
      pal = nextPal;
      if (mode === "paused") {
        stepGlow(0);
        stepDrift(0);
        stepPlay(0);
      }
    });
    visibilityListeners.push(function (hidden) {
      tabHidden = hidden;
      if (!hidden) {
        lastTs = 0;
        scheduleFrame();
      }
    });
    if ("IntersectionObserver" in window) {
      var io = new IntersectionObserver(function (entries) {
        inView = entries[0].isIntersecting;
        if (inView) {
          lastTs = 0;
          scheduleFrame();
        }
      }, { threshold: 0.02 });
      io.observe(stage);
    }

    var resizeTimer = null;
    window.addEventListener("resize", function () {
      clearTimeout(resizeTimer);
      resizeTimer = setTimeout(resizeAll, 120);
    });
    if (document.fonts && document.fonts.ready) {
      document.fonts.ready.then(measureBricks);
    }
    window.addEventListener("pigo:lang", function () {
      wrapBricks();
      setTimeout(measureBricks, 20);
      syncHudLabels();
    });

    wrapBricks();
    resizeAll();
    seedDrift();
    syncHudLabels();
    runIntro();
  }

  /* ---------------- 4. PassingRibbon (slow-motion blast) ---------------- */

  function initPassingRibbon() {
    var canvas = document.querySelector("canvas[data-passing]");
    if (!canvas) return;

    var pal = getPalette();
    var info = setupCanvas(canvas);
    var inView = true;
    var tabHidden = document.hidden;
    var rafId = null;
    var lastTs = 0;
    var timeScale = 1;
    var flashAlpha = 0;
    var pointer = { x: -999, y: -999, active: false };

    var TOKENS = [
      "𝛑", "pigo", "go test", "semantic_edit", "blast_radius",
      "repo_map", "/model", "/fork", "/tree", "bash", "grep",
      "edit", "LSP", "AST", "✓ PASS", ":=", "func", "hook"
    ];
    var items = [];
    var rings = [];
    var sparks = [];

    function seed() {
      items = [];
      var lanes = [0.24, 0.52, 0.78];
      var total = info.w < 600 ? 20 : 34;
      for (var i = 0; i < total; i++) {
        var laneIdx = i % lanes.length;
        var colCount = Math.ceil(total / lanes.length);
        var col = Math.floor(i / lanes.length);
        var spacing = (info.w + 180) / colCount;
        var anchorX = col * spacing - 90 + (laneIdx * 42);
        var anchorY = info.h * lanes[laneIdx];
        var label = TOKENS[i % TOKENS.length];
        items.push({
          text: label,
          ax: anchorX,
          ay: anchorY,
          x: anchorX,
          y: anchorY,
          vx: 0,
          vy: 0,
          speed: (laneIdx === 1 ? -1 : 1) * (18 + laneIdx * 5),
          phase: Math.random() * Math.PI * 2,
          accent: i % 5 === 0
        });
      }
    }

    function drawFrame(dt) {
      var ctx = info.ctx;
      var w = info.w;
      var h = info.h;
      ctx.clearRect(0, 0, w, h);

      var effDt = dt * timeScale;
      if (timeScale < 1) {
        timeScale = Math.min(1, timeScale + dt * 0.56);
      }

      if (flashAlpha > 0.005) {
        ctx.fillStyle = rgba(pal.accent, flashAlpha);
        ctx.fillRect(0, 0, w, h);
        flashAlpha *= Math.pow(0.08, dt);
      }

      ctx.textAlign = "center";
      ctx.textBaseline = "middle";
      ctx.font = '500 13.5px "SF Mono", "JetBrains Mono", Menlo, Consolas, monospace';

      for (var i = 0; i < items.length; i++) {
        var it = items[i];
        it.phase += effDt * 1.1;
        it.ax += it.speed * effDt;
        if (it.ax > w + 100) {
          it.ax = -100;
          it.x = it.ax;
        } else if (it.ax < -100) {
          it.ax = w + 100;
          it.x = it.ax;
        }
        var targetY = it.ay + Math.sin(it.phase) * 5;

        // Soft pointer repulsion
        if (pointer.active) {
          var pdx = it.x - pointer.x;
          var pdy = it.y - pointer.y;
          var pdist = Math.hypot(pdx, pdy);
          if (pdist > 0.1 && pdist < 115) {
            var push = (1 - pdist / 115) * 260;
            it.vx += (pdx / pdist) * push * effDt;
            it.vy += (pdy / pdist) * push * effDt;
          }
        }

        // Spring back to lane anchor
        var k = 10.5;
        it.vx += (it.ax - it.x) * k * effDt;
        it.vy += (targetY - it.y) * k * effDt;
        var damp = Math.pow(0.18, effDt);
        it.vx *= damp;
        it.vy *= damp;
        it.x += it.vx * effDt;
        it.y += it.vy * effDt;

        var disp = Math.hypot(it.x - it.ax, it.y - targetY);
        ctx.fillStyle = it.accent || disp > 22 ? pal.tokenAccent : pal.tokenColor;
        ctx.fillText(it.text, it.x, it.y);
      }

      // Blast rings
      for (var ri = rings.length - 1; ri >= 0; ri--) {
        var ring = rings[ri];
        ring.life += effDt;
        if (ring.life >= ring.maxLife) {
          rings.splice(ri, 1);
          continue;
        }
        var rf = ring.life / ring.maxLife;
        var rr = ring.r + (ring.maxR - ring.r) * (1 - Math.pow(1 - rf, 3));
        ctx.beginPath();
        ctx.arc(ring.x, ring.y, rr, 0, Math.PI * 2);
        ctx.strokeStyle = rgba(pal.accent, (1 - rf) * 0.6);
        ctx.lineWidth = 1.8;
        ctx.stroke();
      }

      // Dust sparks
      for (var si = sparks.length - 1; si >= 0; si--) {
        var sp = sparks[si];
        sp.life += effDt;
        if (sp.life >= sp.maxLife) {
          sparks.splice(si, 1);
          continue;
        }
        sp.x += sp.vx * effDt;
        sp.y += sp.vy * effDt;
        sp.vx *= 0.96;
        sp.vy *= 0.96;
        var sf = 1 - sp.life / sp.maxLife;
        ctx.globalAlpha = sf;
        ctx.fillStyle = sp.color;
        ctx.beginPath();
        ctx.arc(sp.x, sp.y, sp.r, 0, Math.PI * 2);
        ctx.fill();
      }
      ctx.globalAlpha = 1;
    }

    function triggerBlast(bx, by) {
      timeScale = 0.22;
      flashAlpha = 0.14;
      rings.push({ x: bx, y: by, r: 8, maxR: 150, life: 0, maxLife: 0.6 });
      rings.push({ x: bx, y: by, r: 4, maxR: 92, life: 0, maxLife: 0.44 });
      for (var i = 0; i < 24; i++) {
        var ang = Math.random() * Math.PI * 2;
        var spd = 90 + Math.random() * 240;
        sparks.push({
          x: bx,
          y: by,
          vx: Math.cos(ang) * spd,
          vy: Math.sin(ang) * spd,
          r: 1.5 + Math.random() * 2,
          life: 0,
          maxLife: 0.55 + Math.random() * 0.4,
          color: pal.particles[i % pal.particles.length]
        });
      }
      for (var j = 0; j < items.length; j++) {
        var it = items[j];
        var dx = it.x - bx;
        var dy = it.y - by;
        var dist = Math.hypot(dx, dy);
        if (dist > 0.1 && dist < 240) {
          var force = (1 - dist / 240) * 620;
          it.vx += (dx / dist) * force;
          it.vy += (dy / dist) * force;
        }
      }
      SynthAudio.blast();
    }

    function tick(ts) {
      rafId = null;
      if (!inView || tabHidden || REDUCE) return;
      if (!lastTs) lastTs = ts;
      var dt = Math.min(0.05, (ts - lastTs) / 1000);
      lastTs = ts;
      drawFrame(dt);
      rafId = requestAnimationFrame(tick);
    }

    function schedule() {
      if (rafId !== null || !inView || tabHidden || REDUCE) return;
      rafId = requestAnimationFrame(tick);
    }

    seed();
    drawFrame(0.016);
    if (REDUCE) return;

    canvas.addEventListener("pointermove", function (ev) {
      var r = canvas.getBoundingClientRect();
      pointer.x = ev.clientX - r.left;
      pointer.y = ev.clientY - r.top;
      pointer.active = true;
    });
    canvas.addEventListener("pointerleave", function () {
      pointer.active = false;
    });
    canvas.addEventListener("click", function (ev) {
      var r = canvas.getBoundingClientRect();
      triggerBlast(ev.clientX - r.left, ev.clientY - r.top);
    });

    themeListeners.push(function (nextPal) {
      pal = nextPal;
      drawFrame(0);
    });
    visibilityListeners.push(function (hidden) {
      tabHidden = hidden;
      if (!hidden) { lastTs = 0; schedule(); }
    });
    if ("IntersectionObserver" in window) {
      var io = new IntersectionObserver(function (entries) {
        inView = entries[0].isIntersecting;
        if (inView) { lastTs = 0; schedule(); }
      }, { threshold: 0.02 });
      io.observe(canvas);
    }
    var rTimer = null;
    window.addEventListener("resize", function () {
      clearTimeout(rTimer);
      rTimer = setTimeout(function () {
        info = setupCanvas(canvas);
        seed();
        drawFrame(0);
      }, 120);
    });

    schedule();
  }

  /* ---------------- 5. LoopScrubber (interactive SVG + 41-tick scale) ---------------- */

  function initLoopScrubber() {
    var lab = document.querySelector("[data-loop-lab]");
    if (!lab) return;

    var scaleGroup = lab.querySelector("[data-scale]");
    var track = lab.querySelector("[data-loop-track]");
    var badge = lab.querySelector("[data-loop-badge]");
    var badgeText = lab.querySelector("[data-loop-badge-text]");
    var orb = lab.querySelector("[data-loop-orb]");
    var toggleBtn = lab.querySelector("[data-loop-toggle]");
    var fileEl = lab.querySelector("[data-loop-file]");
    var codeEl = lab.querySelector("[data-loop-code]");
    var noteEl = lab.querySelector("[data-loop-note]");
    var nodes = Array.prototype.slice.call(lab.querySelectorAll(".loop-node[data-stage]"));

    var STAGES = [
      {
        at: 0.0,
        file: { en: "agent/core.go · AgentCore.Run", zh: "agent/core.go · AgentCore.Run" },
        lines: {
          en: [
            ["hi", "ctx, prompt := loadPrompt(input)"],
            ["dim", "// base + env + PIGO.md / AGENTS.md"],
            ["", "state.Append(userMessage(prompt))"],
            ["ok", "✓ ready for turn 1"]
          ],
          zh: [
            ["hi", "ctx, prompt := loadPrompt(input)"],
            ["dim", "// 基座 + 环境 + PIGO.md / AGENTS.md"],
            ["", "state.Append(userMessage(prompt))"],
            ["ok", "✓ 就绪，进入第 1 轮"]
          ]
        },
        note: {
          en: "Assembles layered instructions from repo root to cwd so headless -p and TUI behave identically.",
          zh: "按从仓库根到当前目录组装分层指令，保证 headless -p 与 TUI 行为完全一致。"
        }
      },
      {
        at: 0.25,
        file: { en: "agent/loop.go · streamAssistantResponse", zh: "agent/loop.go · streamAssistantResponse" },
        lines: {
          en: [
            ["hi", "reply := provider.Stream(ctx, req)"],
            ["", "for ev := range reply {"],
            ["", "  emit(\"message_update\", ev)"],
            ["dim", "  // stop_reason: \"tool_use\""],
            ["", "}"]
          ],
          zh: [
            ["hi", "reply := provider.Stream(ctx, req)"],
            ["", "for ev := range reply {"],
            ["", "  emit(\"message_update\", ev)"],
            ["dim", "  // stop_reason: \"tool_use\""],
            ["", "}"]
          ]
        },
        note: {
          en: "Streams SSE tokens from any configured provider and inspects StopReason to decide whether tools run.",
          zh: "流式接收任意 Provider 的 SSE 响应，根据 StopReason 判断是否进入工具调用分支。"
        }
      },
      {
        at: 0.5,
        file: { en: "internal/semantic · ToolExecutor", zh: "internal/semantic · ToolExecutor" },
        lines: {
          en: [
            ["hi", "res := exec(\"semantic_edit\", args)"],
            ["", "mutation.InvalidateStaleEvidence()"],
            ["", "state.Append(toolResult(res))"],
            ["ok", "✓ syntax ok · loop continues"]
          ],
          zh: [
            ["hi", "res := exec(\"semantic_edit\", args)"],
            ["", "mutation.InvalidateStaleEvidence()"],
            ["", "state.Append(toolResult(res))"],
            ["ok", "✓ 语法通过 · 继续下一轮"]
          ]
        },
        note: {
          en: "Validates JSON schema, executes edits or bash, and marks prior review evidence STALE on every mutation.",
          zh: "校验 JSON Schema 并执行编辑或命令；每次文件变更都会自动将旧审查证据标为 STALE。"
        }
      },
      {
        at: 0.75,
        file: { en: "internal/review · DeliveryGate", zh: "internal/review · DeliveryGate" },
        lines: {
          en: [
            ["hi", "gate := review.Run(level=\"standard\")"],
            ["", "go build ./..."],
            ["", "go test -json -count=1 ./pkg"],
            ["ok", "✓ AST test-weakening check clean"]
          ],
          zh: [
            ["hi", "gate := review.Run(level=\"standard\")"],
            ["", "go build ./..."],
            ["", "go test -json -count=1 ./pkg"],
            ["ok", "✓ AST 测试削弱扫描通过"]
          ]
        },
        note: {
          en: "When --review is on, failures bounce straight back to the model for repair before finishing (max 2 rounds).",
          zh: "开启 --review 后，构建或测试失败会直接打回给模型修复，无需手敲任何斜杠命令（最多 2 轮）。"
        }
      },
      {
        at: 1.0,
        file: { en: "agent/loop.go · finish()", zh: "agent/loop.go · finish()" },
        lines: {
          en: [
            ["hi", "session.Save(state.Snapshot())"],
            ["", "hooks.Emit(\"session_end\")"],
            ["", "return verifiedSummary"],
            ["ok", "✓ single exit · state flushed"]
          ],
          zh: [
            ["hi", "session.Save(state.Snapshot())"],
            ["", "hooks.Emit(\"session_end\")"],
            ["", "return verifiedSummary"],
            ["ok", "✓ 唯一出口 · 状态已落盘"]
          ]
        },
        note: {
          en: "Both inner turn and outer follow-up loops converge on one finish() exit so cleanup never drifts.",
          zh: "内层 turn 循环与外层后续消息循环统一汇入 finish() 出口，确保清理与持久化始终可靠。"
        }
      }
    ];

    var ticks = [];
    if (scaleGroup) {
      for (var i = 0; i <= 40; i++) {
        var x = 60 + i * 13;
        var major = i % 10 === 0;
        var line = document.createElementNS(SVG_NS, "line");
        line.setAttribute("class", "loop-tick");
        line.setAttribute("x1", x);
        line.setAttribute("x2", x);
        line.setAttribute("y1", major ? 216 : 221);
        line.setAttribute("y2", 228);
        scaleGroup.appendChild(line);
        ticks.push({ el: line, x: x, major: major });
      }
    }

    var progress = 0;
    var playing = !REDUCE;
    var inView = true;
    var tabHidden = document.hidden;
    var dragging = false;
    var activeIdx = -1;
    var rafId = null;
    var lastTs = 0;

    function syncToggleLabel() {
      if (!toggleBtn) return;
      var zh = currentLang() === "zh";
      toggleBtn.setAttribute("aria-pressed", playing ? "false" : "true");
      toggleBtn.textContent = playing
        ? (zh ? "暂停" : "Pause")
        : (zh ? "播放" : "Play");
    }

    function renderTelemetry(idx, force) {
      if (!force && idx === activeIdx) return;
      activeIdx = idx;
      var st = STAGES[idx];
      var lang = currentLang();
      if (fileEl) fileEl.textContent = st.file[lang];
      if (noteEl) noteEl.textContent = st.note[lang];
      if (codeEl) {
        codeEl.textContent = "";
        var lines = st.lines[lang];
        for (var i = 0; i < lines.length; i++) {
          var cls = lines[i][0];
          var txt = lines[i][1];
          var span = document.createElement("span");
          if (cls === "hi") span.className = "tok-hi";
          else if (cls === "ok") span.className = "tok-ok";
          else if (cls === "dim") span.className = "tok-dim";
          span.textContent = txt + (i < lines.length - 1 ? "\n" : "");
          codeEl.appendChild(span);
        }
      }
      for (var n = 0; n < nodes.length; n++) {
        nodes[n].classList.toggle("is-current", n === idx);
      }
    }

    function applyProgress(p, forceText) {
      progress = clamp(p, 0, 1);
      var x = 60 + progress * 520;
      if (orb) orb.setAttribute("cx", x.toFixed(1));
      if (badge) badge.setAttribute("transform", "translate(" + x.toFixed(1) + " 198)");
      var pct = Math.round(progress * 100);
      if (badgeText) badgeText.textContent = pct + "%";
      if (track) track.setAttribute("aria-valuenow", String(pct));

      for (var i = 0; i < ticks.length; i++) {
        var t = ticks[i];
        var dist = Math.abs(t.x - x);
        var lit = dist < 24;
        t.el.classList.toggle("is-lit", lit);
        var baseTop = t.major ? 216 : 221;
        var grow = lit ? Math.round((1 - dist / 24) * 6) : 0;
        t.el.setAttribute("y1", String(baseTop - grow));
      }

      var nearest = Math.round(progress * 4);
      renderTelemetry(clamp(nearest, 0, 4), forceText);
    }

    function setFromClientX(clientX) {
      if (!track) return;
      var svg = track.ownerSVGElement;
      if (!svg) return;
      var r = svg.getBoundingClientRect();
      var svgX = ((clientX - r.left) / Math.max(1, r.width)) * 640;
      applyProgress((svgX - 60) / 520);
    }

    function tick(ts) {
      rafId = null;
      if (!playing || !inView || tabHidden || dragging || REDUCE) return;
      if (!lastTs) lastTs = ts;
      var dt = Math.min(0.05, (ts - lastTs) / 1000);
      lastTs = ts;
      var next = progress + dt / 9.2;
      if (next > 1) next = 0;
      applyProgress(next);
      rafId = requestAnimationFrame(tick);
    }

    function schedule() {
      if (rafId !== null || !playing || !inView || tabHidden || dragging || REDUCE) return;
      rafId = requestAnimationFrame(tick);
    }

    if (track) {
      track.addEventListener("pointerdown", function (ev) {
        dragging = true;
        playing = false;
        syncToggleLabel();
        if (track.setPointerCapture) {
          try { track.setPointerCapture(ev.pointerId); } catch (e) {}
        }
        setFromClientX(ev.clientX);
      });
      track.addEventListener("pointermove", function (ev) {
        if (!dragging) return;
        setFromClientX(ev.clientX);
      });
      var endDrag = function () { dragging = false; };
      track.addEventListener("pointerup", endDrag);
      track.addEventListener("pointercancel", endDrag);
      track.addEventListener("keydown", function (ev) {
        if (ev.key === "ArrowRight" || ev.key === "ArrowLeft") {
          ev.preventDefault();
          playing = false;
          syncToggleLabel();
          var delta = (ev.shiftKey ? 0.25 : 0.025) * (ev.key === "ArrowRight" ? 1 : -1);
          applyProgress(progress + delta);
        }
      });
    }

    nodes.forEach(function (node) {
      node.addEventListener("click", function () {
        var idx = parseInt(node.getAttribute("data-stage") || "0", 10);
        playing = false;
        syncToggleLabel();
        applyProgress(idx / 4);
      });
    });

    if (toggleBtn) {
      toggleBtn.addEventListener("click", function () {
        if (REDUCE) return;
        playing = !playing;
        syncToggleLabel();
        if (playing) {
          lastTs = 0;
          schedule();
        }
      });
    }

    visibilityListeners.push(function (hidden) {
      tabHidden = hidden;
      if (!hidden) { lastTs = 0; schedule(); }
    });
    if ("IntersectionObserver" in window) {
      var io = new IntersectionObserver(function (entries) {
        inView = entries[0].isIntersecting;
        lab.classList.toggle("is-active", inView);
        if (inView) { lastTs = 0; schedule(); }
      }, { threshold: 0.12 });
      io.observe(lab);
    } else {
      lab.classList.add("is-active");
    }

    window.addEventListener("pigo:lang", function () {
      syncToggleLabel();
      applyProgress(progress, true);
    });

    syncToggleLabel();
    applyProgress(0, true);
    schedule();
  }

  /* ---------------- 6. SiteChoreography (all pages) ---------------- */

  function initReadingProgress() {
    var nav = document.querySelector(".nav");
    if (!nav || REDUCE) return;
    var bar = document.createElement("div");
    bar.className = "reading-progress";
    bar.setAttribute("aria-hidden", "true");
    nav.appendChild(bar);

    var queued = false;
    function update() {
      queued = false;
      var max = document.documentElement.scrollHeight - window.innerHeight;
      var ratio = max > 0 ? clamp(window.scrollY / max, 0, 1) : 0;
      bar.style.transform = "scaleX(" + ratio.toFixed(4) + ")";
    }
    window.addEventListener("scroll", function () {
      if (!queued) {
        queued = true;
        requestAnimationFrame(update);
      }
    }, { passive: true });
    update();
  }

  function decorateFeatureTerminals() {
    var pres = document.querySelectorAll(".feature-media pre code");
    for (var i = 0; i < pres.length; i++) {
      var code = pres[i];
      var raw = code.textContent || "";
      var lines = raw.split("\n");
      code.textContent = "";
      for (var j = 0; j < lines.length; j++) {
        var lineEl = document.createElement("span");
        lineEl.className = "term-line";
        lineEl.style.setProperty("--li", String(j));
        lineEl.textContent = lines[j];
        if (j === lines.length - 1 && !REDUCE) {
          var cursor = document.createElement("span");
          cursor.className = "term-cursor";
          cursor.setAttribute("aria-hidden", "true");
          lineEl.appendChild(cursor);
        }
        code.appendChild(lineEl);
      }
    }
  }

  function revealFeatureHeading(h) {
    if (REDUCE || !h || h.dataset.twDone === "1") return;
    var text = h.textContent || "";
    if (!text) return;
    var spans = [];
    var frag = document.createDocumentFragment();
    for (var i = 0; i < text.length; i++) {
      var s = document.createElement("span");
      s.textContent = text.charAt(i);
      s.style.opacity = "0";
      frag.appendChild(s);
      spans.push(s);
    }
    h.textContent = "";
    h.appendChild(frag);
    h.dataset.twDone = "1";

    for (var j = 0; j < spans.length; j++) {
      if (spans[j].animate) {
        spans[j].animate(
          [{ opacity: 0 }, { opacity: 1 }],
          {
            duration: 280,
            delay: j * 22,
            easing: "ease-out",
            fill: "forwards"
          }
        );
      } else {
        spans[j].style.opacity = "1";
      }
    }
    var restoreAfter = spans.length * 22 + 320;
    setTimeout(function () {
      if (h.dataset.twDone === "1") {
        h.textContent = text;
      }
    }, restoreAfter);
  }

  function initScrollReveals() {
    var targets = Array.prototype.slice.call(
      document.querySelectorAll(".feature-row, .diagram, .shot, .note, .loop-lab")
    );
    if (!targets.length) return;

    if (REDUCE || !("IntersectionObserver" in window)) {
      targets.forEach(function (el) { el.classList.add("is-active"); });
      return;
    }

    targets.forEach(function (el) { el.classList.add("reveal"); });

    var activeIO = new IntersectionObserver(function (entries) {
      entries.forEach(function (e) {
        if (e.isIntersecting) {
          e.target.classList.add("is-active");
          var h2 = e.target.querySelector(".feature-text h2");
          if (h2) revealFeatureHeading(h2);
          activeIO.unobserve(e.target);
        }
      });
    }, { threshold: 0.14 });

    var viewIO = new IntersectionObserver(function (entries) {
      entries.forEach(function (e) {
        e.target.classList.toggle("is-inview", e.isIntersecting);
      });
    }, { threshold: 0.05 });

    targets.forEach(function (el) {
      activeIO.observe(el);
      if (el.classList.contains("feature-row")) viewIO.observe(el);
    });

    window.addEventListener("pigo:lang", function () {
      var hs = document.querySelectorAll(".feature-text h2");
      for (var i = 0; i < hs.length; i++) {
        delete hs[i].dataset.twDone;
      }
    });
  }

  function initCardSpotlight() {
    if (REDUCE) return;
    var cards = document.querySelectorAll(".feature-media");
    for (var i = 0; i < cards.length; i++) {
      (function (card) {
        card.addEventListener("pointermove", function (ev) {
          var r = card.getBoundingClientRect();
          card.style.setProperty("--mx", (ev.clientX - r.left).toFixed(1) + "px");
          card.style.setProperty("--my", (ev.clientY - r.top).toFixed(1) + "px");
        });
      })(cards[i]);
    }
  }

  function initCopySparks() {
    if (REDUCE) return;
    document.addEventListener("click", function (ev) {
      var btn = ev.target.closest ? ev.target.closest(".copy-btn") : null;
      if (!btn) return;
      var r = btn.getBoundingClientRect();
      var cx = r.left + r.width * 0.5;
      var cy = r.top + r.height * 0.5;
      var pal = getPalette();
      for (var i = 0; i < 7; i++) {
        var dot = document.createElement("span");
        dot.className = "copy-spark";
        dot.style.left = cx + "px";
        dot.style.top = cy + "px";
        dot.style.background = pal.particles[i % pal.particles.length];
        document.body.appendChild(dot);

        var ang = (Math.PI * 2 * i) / 7 + (Math.random() - 0.5) * 0.4;
        var dist = 20 + Math.random() * 20;
        var dx = Math.cos(ang) * dist;
        var dy = Math.sin(ang) * dist;

        if (dot.animate) {
          var anim = dot.animate(
            [
              { transform: "translate(-50%, -50%) scale(1)", opacity: 1 },
              { transform: "translate(calc(-50% + " + dx.toFixed(1) + "px), calc(-50% + " + dy.toFixed(1) + "px)) scale(0.2)", opacity: 0 }
            ],
            { duration: 460, easing: "cubic-bezier(.22,1,.36,1)", fill: "forwards" }
          );
          anim.onfinish = (function (el) {
            return function () { if (el.parentNode) el.parentNode.removeChild(el); };
          })(dot);
        } else {
          setTimeout((function (el) {
            return function () { if (el.parentNode) el.parentNode.removeChild(el); };
          })(dot), 480);
        }
      }
    });
  }

  function initTocScrollSpy() {
    var links = Array.prototype.slice.call(
      document.querySelectorAll('.doc-toc a[href^="#"]')
    );
    if (!links.length || !("IntersectionObserver" in window)) return;

    var linkMap = {};
    var headings = [];
    links.forEach(function (a) {
      var id = a.getAttribute("href").slice(1);
      var target = document.getElementById(id);
      if (target) {
        linkMap[id] = a;
        headings.push(target);
      }
    });
    if (!headings.length) return;

    var setActive = function (id) {
      links.forEach(function (a) { a.classList.remove("toc-active"); });
      if (linkMap[id]) linkMap[id].classList.add("toc-active");
    };

    var io = new IntersectionObserver(function (entries) {
      var visible = entries.filter(function (e) { return e.isIntersecting; });
      if (visible.length) {
        visible.sort(function (a, b) {
          return a.boundingClientRect.top - b.boundingClientRect.top;
        });
        setActive(visible[0].target.id);
      }
    }, { rootMargin: "-15% 0px -70% 0px", threshold: 0 });

    headings.forEach(function (h) { io.observe(h); });
  }

  /* ---------------- Boot ---------------- */

  function boot() {
    if (!REDUCE) {
      document.documentElement.classList.add("js-anim");
    }
    watchThemeAndVisibility();
    initReadingProgress();
    decorateFeatureTerminals();
    initHeroArcade();
    initPassingRibbon();
    initLoopScrubber();
    initScrollReveals();
    initCardSpotlight();
    initCopySparks();
    initTocScrollSpy();
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", boot);
  } else {
    boot();
  }
})();
