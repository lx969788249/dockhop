// 管理员鉴权与无状态 HMAC-SHA256 会话 Cookie。
//
// 安全约束：
//   - ADMIN_USER / ADMIN_PASS / SESSION_SECRET 任一未配置时默认拒绝访问（fail-closed）；
//   - 账号与密码全部走 SHA-256（或 PBKDF2-SHA256 哈希）+ 常量时间逐字节比对，防时序侧信道；
//   - 支持 ADMIN_PASS 直接存明文密钥或 "pbkdf2:sha256:<迭代次数>:<hex盐>:<hex摘要>" 哈希；
//   - 会话 Cookie 使用 HttpOnly + Secure + SameSite=Strict，写操作额外核对同源 Origin。

const SESSION_COOKIE = "dockhop_session";
const SESSION_TTL_SEC = 12 * 3600;
const encoder = new TextEncoder();

export function isConfigured(env) {
  return (
    typeof env?.ADMIN_USER === "string" &&
    env.ADMIN_USER.trim().length > 0 &&
    typeof env?.ADMIN_PASS === "string" &&
    env.ADMIN_PASS.length > 0 &&
    typeof env?.SESSION_SECRET === "string" &&
    env.SESSION_SECRET.length >= 16
  );
}

export async function verifyCredentials(env, username, password) {
  if (!isConfigured(env)) return false;
  if (typeof username !== "string" || typeof password !== "string") return false;
  const userOK = await timingSafeHashEqual(username.trim(), env.ADMIN_USER.trim());
  const passOK = await verifyPassword(password, env.ADMIN_PASS);
  return userOK && passOK;
}

async function verifyPassword(provided, stored) {
  if (stored.startsWith("pbkdf2:sha256:")) {
    const parts = stored.split(":");
    if (parts.length !== 5) return false;
    const iterations = Number(parts[2]);
    const salt = fromHex(parts[3]);
    const expected = fromHex(parts[4]);
    if (!Number.isInteger(iterations) || iterations < 10000 || iterations > 600000 || !salt || !expected) {
      return false;
    }
    const key = await crypto.subtle.importKey("raw", encoder.encode(provided), "PBKDF2", false, ["deriveBits"]);
    const derived = new Uint8Array(
      await crypto.subtle.deriveBits({ name: "PBKDF2", hash: "SHA-256", salt, iterations }, key, expected.length * 8)
    );
    return constantTimeEqual(derived, expected);
  }
  return timingSafeHashEqual(provided, stored);
}

async function timingSafeHashEqual(a, b) {
  const [ha, hb] = await Promise.all([
    crypto.subtle.digest("SHA-256", encoder.encode(a)),
    crypto.subtle.digest("SHA-256", encoder.encode(b)),
  ]);
  return constantTimeEqual(new Uint8Array(ha), new Uint8Array(hb));
}

function constantTimeEqual(a, b) {
  if (a.length !== b.length) return false;
  let diff = 0;
  for (let i = 0; i < a.length; i++) {
    diff |= a[i] ^ b[i];
  }
  return diff === 0;
}

export async function createSessionCookie(env, username) {
  const now = Math.floor(Date.now() / 1000);
  const nonce = new Uint8Array(12);
  crypto.getRandomValues(nonce);
  const payload = toBase64Url(
    encoder.encode(JSON.stringify({ u: username, iat: now, exp: now + SESSION_TTL_SEC, n: toHex(nonce) }))
  );
  const sig = await signPayload(env.SESSION_SECRET, payload);
  const token = `${payload}.${sig}`;
  return `${SESSION_COOKIE}=${token}; Path=/; HttpOnly; Secure; SameSite=Strict; Max-Age=${SESSION_TTL_SEC}`;
}

export function clearSessionCookie() {
  return `${SESSION_COOKIE}=; Path=/; HttpOnly; Secure; SameSite=Strict; Max-Age=0`;
}

export async function readSession(request, env) {
  if (!isConfigured(env)) return null;
  const cookieHeader = request.headers.get("cookie") ?? "";
  const token = parseCookie(cookieHeader, SESSION_COOKIE);
  if (!token) return null;
  const dot = token.indexOf(".");
  if (dot <= 0 || dot === token.length - 1) return null;
  const payload = token.slice(0, dot);
  const sig = token.slice(dot + 1);
  const expectedSig = await signPayload(env.SESSION_SECRET, payload);
  if (!constantTimeEqual(encoder.encode(sig), encoder.encode(expectedSig))) {
    return null;
  }
  try {
    const data = JSON.parse(new TextDecoder().decode(fromBase64Url(payload)));
    const now = Math.floor(Date.now() / 1000);
    if (!data || typeof data.u !== "string" || typeof data.exp !== "number" || data.exp <= now) {
      return null;
    }
    const userOK = await timingSafeHashEqual(data.u, env.ADMIN_USER.trim());
    if (!userOK) return null;
    return { username: data.u, exp: data.exp };
  } catch {
    return null;
  }
}

// verifySameOrigin 校验写操作同源，配合 SameSite=Strict 形成双重 CSRF 防护。
export function verifySameOrigin(request) {
  const url = new URL(request.url);
  const origin = request.headers.get("origin");
  if (origin && origin !== url.origin) {
    return false;
  }
  const fetchSite = request.headers.get("sec-fetch-site");
  if (fetchSite && fetchSite !== "same-origin" && fetchSite !== "none") {
    return false;
  }
  return true;
}

export async function allowLoginAttempt(request, env) {
  if (!env?.AUTH_LIMIT || typeof env.AUTH_LIMIT.limit !== "function") {
    return true;
  }
  const ip = request.headers.get("cf-connecting-ip") ?? "unknown";
  const { success } = await env.AUTH_LIMIT.limit({ key: `login:${ip}` });
  return Boolean(success);
}

async function signPayload(secret, payload) {
  const key = await crypto.subtle.importKey("raw", encoder.encode(secret), { name: "HMAC", hash: "SHA-256" }, false, [
    "sign",
  ]);
  const mac = new Uint8Array(await crypto.subtle.sign("HMAC", key, encoder.encode(payload)));
  return toBase64Url(mac);
}

function parseCookie(header, name) {
  for (const part of header.split(";")) {
    const idx = part.indexOf("=");
    if (idx < 0) continue;
    const k = part.slice(0, idx).trim();
    if (k === name) return part.slice(idx + 1).trim();
  }
  return "";
}

function toBase64Url(bytes) {
  let bin = "";
  for (let i = 0; i < bytes.length; i++) bin += String.fromCharCode(bytes[i]);
  return btoa(bin).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/g, "");
}

function fromBase64Url(str) {
  const pad = str.length % 4 === 0 ? "" : "=".repeat(4 - (str.length % 4));
  const b64 = str.replace(/-/g, "+").replace(/_/g, "/") + pad;
  const bin = atob(b64);
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out;
}

function toHex(bytes) {
  return Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join("");
}

function fromHex(str) {
  if (typeof str !== "string" || str.length === 0 || str.length % 2 !== 0 || !/^[0-9a-f]+$/i.test(str)) {
    return null;
  }
  const out = new Uint8Array(str.length / 2);
  for (let i = 0; i < out.length; i++) {
    out[i] = parseInt(str.slice(i * 2, i * 2 + 2), 16);
  }
  return out;
}
