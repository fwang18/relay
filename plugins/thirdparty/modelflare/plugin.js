// Modelflare video gateway (https://modelflare.dev): one OpenAI-style task API,
// POST /v1/videos → GET /v1/videos/{id} → GET /v1/videos/{id}/content, in front
// of MiniMax, Kling, Seedance and Wan. Each vendor family takes its own body on
// that path, so the plugin accepts one small intent (prompt, duration,
// resolution, ratio, audio, optional first frame URL), validates it against the
// model's published options, and builds the family body itself. Billing facts
// come from the normalized intent, which is exactly what is sent upstream.
//
// Deliberately out of scope for this version: reference images/videos/audio,
// editing and extension workflows, duration -1, Base64 media, multipart uploads.
// Every extra client field is dropped, so nothing outside the billed facts can
// raise the upstream charge.

const RATIOS_ALL = ["16:9", "9:16", "1:1", "4:3", "3:4", "21:9", "adaptive"];

// Options copied from Modelflare's /api/pricing media contracts (2026-11-27).
const MODELS = {
  "MiniMax-H3": {
    family: "minimax",
    resolutions: ["768p", "2k"],
    defaultResolution: "768p",
    seconds: [4, 5, 6, 8, 10, 15],
    defaultSeconds: 5,
    ratios: RATIOS_ALL,
    defaultRatio: "16:9",
    audio: false,
  },
  "kling-2.5-turbo": {
    family: "kling",
    resolutions: ["720p", "1080p"],
    defaultResolution: "720p",
    seconds: [5, 10],
    defaultSeconds: 5,
    ratios: ["16:9", "9:16", "1:1"],
    defaultRatio: "16:9",
    audio: false,
    modes: { "720p": "std", "1080p": "pro" },
  },
  "kling-3.0": {
    family: "kling",
    // 4k is offered upstream but not sold here (2026-11-27 pricing decision).
    resolutions: ["720p", "1080p"],
    defaultResolution: "720p",
    seconds: [3, 5, 8, 10, 15],
    defaultSeconds: 5,
    ratios: ["16:9", "9:16", "1:1"],
    defaultRatio: "16:9",
    audio: true,
    modes: { "720p": "std", "1080p": "pro" },
  },
  "seedance-2.0-fast": {
    family: "seedance",
    resolutions: ["480p", "720p"],
    defaultResolution: "720p",
    seconds: range(4, 15),
    defaultSeconds: 5,
    ratios: RATIOS_ALL,
    defaultRatio: "16:9",
    audio: true,
  },
  "seedance-2.5": {
    family: "seedance",
    // 1080p is offered upstream but not sold here (2026-11-27 pricing decision).
    resolutions: ["480p", "720p"],
    defaultResolution: "720p",
    seconds: range(4, 30),
    defaultSeconds: 5,
    ratios: RATIOS_ALL,
    defaultRatio: "16:9",
    audio: true,
  },
  "wan3.0-video": {
    family: "wan",
    resolutions: ["480p", "720p", "1080p"],
    defaultResolution: "720p",
    seconds: range(2, 30),
    defaultSeconds: 5,
    ratios: ["16:9", "9:16", "1:1", "4:3", "3:4", "adaptive"],
    defaultRatio: "16:9",
    audio: true,
  },
};

const MAX_PROMPT_CHARS = 4000;
const MAX_URL_CHARS = 2048;

function range(from, to) {
  const out = [];
  for (let i = from; i <= to; i++) out.push(i);
  return out;
}

export const meta = {
  apiVersion: 1,
  key: "modelflare",
  name: "Modelflare Video",
  icon: "text:MF",
  description: {
    en: "Modelflare video gateway: MiniMax-H3, Kling, Seedance and Wan text-to-video and first-frame image-to-video",
    zh: "Modelflare 视频网关：MiniMax-H3、可灵、Seedance、万相的文生视频和首帧图生视频",
  },
  version: "0.1.1",
  author: { name: "relay" },
  baseUrl: "https://modelflare.dev",
  models: Object.keys(MODELS),
  fetchMode: "per_task",
  usageSchema: {
    // Requested video duration in seconds.
    seconds: {
      type: "number",
      unit: "second",
      description: { en: "Video generation unit price", zh: "视频生成单价" },
    },
    // Output resolution of the generated video.
    resolution: {
      enum: ["480p", "720p", "768p", "1080p", "2k"],
      description: { en: "Output video resolution", zh: "输出视频分辨率" },
    },
    // Whether synchronized audio is generated ("on" / "off").
    audio: {
      enum: ["off", "on"],
      enumLabels: { off: { en: "Silent", zh: "无声" }, on: { en: "With audio", zh: "有声" } },
      description: { en: "Generated audio", zh: "生成声音" },
    },
  },
  usageExamples: [
    { label: "MiniMax-H3 768p 5s", facts: { seconds: 5, resolution: "768p", audio: "off" } },
    { label: "kling 720p 5s", facts: { seconds: 5, resolution: "720p", audio: "off" } },
    { label: "kling-3.0 720p 5s audio", facts: { seconds: 5, resolution: "720p", audio: "on" } },
    { label: "seedance 480p 5s", facts: { seconds: 5, resolution: "480p", audio: "off" } },
  ],
  protocols: ["openai_video"],
};

function trimmed(value) {
  return typeof value === "string" ? value.trim() : "";
}

function spec(model) {
  const s = Object.prototype.hasOwnProperty.call(MODELS, model) ? MODELS[model] : null;
  if (!s) throw new Error("unsupported model: " + model);
  return s;
}

function httpUrl(value, name) {
  const url = trimmed(value);
  if (!url) return "";
  if (url.length > MAX_URL_CHARS) throw new Error(name + " is too long");
  if (!/^https?:\/\/[^\s]+$/i.test(url)) throw new Error(name + " must be a public http(s) URL");
  return url;
}

function firstPresent(req, names) {
  for (const name of names) {
    if (req[name] !== undefined && req[name] !== null && req[name] !== "") return req[name];
  }
  return undefined;
}

function toBool(value, name) {
  if (value === undefined) return false;
  if (value === true || value === "true" || value === "on" || value === 1) return true;
  if (value === false || value === "false" || value === "off" || value === 0) return false;
  throw new Error(name + " must be true or false");
}

// Validates a client body and returns the normalized intent. Throws on any
// value outside the model's published options, so the billed facts are always
// within the price table.
function normalize(model, req) {
  const s = spec(model);
  const prompt = trimmed(req.prompt);
  if (!prompt) throw new Error("field prompt is required");
  if (prompt.length > MAX_PROMPT_CHARS) throw new Error("prompt must be at most " + MAX_PROMPT_CHARS + " characters");

  const rawSeconds = firstPresent(req, ["seconds", "duration"]);
  const seconds = rawSeconds === undefined ? s.defaultSeconds : Number(rawSeconds);
  if (!Number.isInteger(seconds) || !s.seconds.includes(seconds))
    throw new Error("seconds for " + model + " must be one of " + s.seconds.join(", "));

  const rawResolution = firstPresent(req, ["resolution"]);
  const resolution = rawResolution === undefined ? s.defaultResolution : String(rawResolution).trim().toLowerCase();
  if (!s.resolutions.includes(resolution)) throw new Error("resolution for " + model + " must be one of " + s.resolutions.join(", "));

  const firstFrame = httpUrl(firstPresent(req, ["first_frame", "image", "input_reference"]), "first_frame");

  const rawRatio = firstPresent(req, ["ratio", "aspect_ratio"]);
  let ratio = rawRatio === undefined ? (firstFrame ? "adaptive" : s.defaultRatio) : String(rawRatio).trim();
  // Kling has no adaptive ratio; with a first frame the vendor follows the image.
  if (ratio === "adaptive" && !s.ratios.includes("adaptive")) ratio = s.defaultRatio;
  if (!s.ratios.includes(ratio)) throw new Error("ratio for " + model + " must be one of " + s.ratios.join(", "));
  // Seedance frame-guided workflows require the adaptive ratio.
  if (firstFrame && s.family === "seedance") ratio = "adaptive";

  const audio = toBool(firstPresent(req, ["audio", "generate_audio", "sound"]), "audio");
  if (audio && !s.audio) throw new Error(model + " does not generate audio");

  const intent = { model: model, prompt: prompt, seconds: seconds, resolution: resolution, ratio: ratio, audio: audio };
  if (firstFrame) intent.first_frame = firstFrame;
  return intent;
}

// Builds the Modelflare body for one model family from a normalized intent.
function vendorBody(intent) {
  const s = spec(intent.model);
  const model = intent.model;
  switch (s.family) {
    case "minimax": {
      const body = { model: model, duration: intent.seconds, seconds: String(intent.seconds), resolution: intent.resolution.toUpperCase(), ratio: intent.ratio };
      if (intent.first_frame) {
        body.content = [
          { type: "text", text: intent.prompt },
          { type: "image_url", image_url: { url: intent.first_frame }, role: "first_frame" },
        ];
      } else {
        body.prompt = intent.prompt;
      }
      return body;
    }
    case "kling": {
      const body = {
        model: model,
        model_name: model,
        prompt: intent.prompt,
        duration: String(intent.seconds),
        mode: s.modes[intent.resolution],
        aspect_ratio: intent.ratio,
      };
      if (s.audio) body.sound = intent.audio ? "on" : "off";
      if (intent.first_frame) body.image = intent.first_frame;
      return body;
    }
    case "seedance": {
      const content = [{ type: "text", text: intent.prompt }];
      if (intent.first_frame) content.push({ type: "image_url", image_url: { url: intent.first_frame }, role: "first_frame" });
      return {
        model: model,
        content: content,
        duration: intent.seconds,
        seconds: String(intent.seconds),
        resolution: intent.resolution,
        ratio: intent.ratio,
        generate_audio: intent.audio,
      };
    }
    case "wan": {
      if (intent.first_frame) {
        return {
          model: model,
          input: { prompt: intent.prompt, media: [{ type: "first_frame", url: intent.first_frame }] },
          parameters: { duration: intent.seconds, resolution: intent.resolution.toUpperCase(), ratio: intent.ratio, audio: intent.audio },
        };
      }
      return {
        model: model,
        prompt: intent.prompt,
        duration: intent.seconds,
        seconds: String(intent.seconds),
        resolution: intent.resolution,
        ratio: intent.ratio,
        audio: intent.audio,
      };
    }
  }
  throw new Error("unsupported model family");
}

function usageFacts(intent) {
  return { seconds: intent.seconds, resolution: intent.resolution, audio: intent.audio === true ? "on" : "off" };
}

export function buildSubmitRequest(ctx) {
  const intent = normalize(ctx.upstreamModel || ctx.model, ctx.requestBody || {});
  return {
    url: ctx.baseUrl + "/v1/videos",
    method: "POST",
    headers: { Authorization: "Bearer " + ctx.apiKey, "Content-Type": "application/json" },
    body: vendorBody(intent),
  };
}

export function parseSubmitResponse(ctx, resp) {
  const body = resp.body || {};
  const taskId = body.id || body.task_id;
  if (!taskId) throw new Error("task_id is empty");
  return { taskId: String(taskId), taskData: body };
}

export function extractUsage(ctx) {
  return usageFacts(normalize(ctx.upstreamModel || ctx.model, ctx.requestBody || {}));
}

// No extractUsageOnComplete: Modelflare bills the delivered length (5.041s for
// a 5s request), which the requested-duration price already covers, so the
// facts reserved at submission are the settled facts.

export function buildQueryRequest(ctx) {
  return { url: ctx.baseUrl + "/v1/videos/" + encodeURIComponent(ctx.taskId), method: "GET", headers: { Authorization: "Bearer " + ctx.apiKey } };
}

export function parseTaskResult(ctx, body) {
  const statuses = {
    queued: "QUEUED",
    pending: "QUEUED",
    processing: "IN_PROGRESS",
    in_progress: "IN_PROGRESS",
    running: "IN_PROGRESS",
    completed: "SUCCESS",
    succeeded: "SUCCESS",
    failed: "FAILURE",
    cancelled: "FAILURE",
    canceled: "FAILURE",
    expired: "FAILURE",
  };
  const mapped = statuses[String((body || {}).status || "").toLowerCase()];
  const result = { status: mapped || "UNKNOWN" };
  if (!mapped) result.reason = "unrecognized status: " + String((body || {}).status || "");
  const progress = Number(body.progress);
  if (Number.isFinite(progress) && progress > 0 && progress < 100) result.progress = progress + "%";
  if (result.status === "FAILURE") {
    const error = body.error && typeof body.error === "object" ? body.error : {};
    result.reason = error.message || body.error_message || body.fail_reason || "task failed";
  }
  return result;
}

export function listArtifacts(task) {
  return task.status === "SUCCESS" ? [{ key: "video", type: "video" }] : [];
}

export function buildContentRequest(ctx) {
  if (ctx.artifactKey !== "video") throw new Error("artifact_not_found");
  return {
    url: ctx.baseUrl + "/v1/videos/" + encodeURIComponent(ctx.upstreamTaskId) + "/content",
    method: ctx.clientRequest.method,
    headers: { Authorization: "Bearer " + ctx.apiKey },
  };
}

function statusName(task) {
  const statuses = { NOT_START: "queued", SUBMITTED: "queued", QUEUED: "queued", IN_PROGRESS: "in_progress", SUCCESS: "completed", FAILURE: "failed" };
  return statuses[task.status] || "unknown";
}

export const protocols = {
  openai_video: {
    decodeRequest: function (ctx) {
      if (!ctx.body || ctx.body.kind !== "json") throw new Error("JSON body required");
      const req = ctx.body.value;
      if (!req || typeof req !== "object" || Array.isArray(req)) throw new Error("JSON object required");
      const intent = normalize(ctx.model, req);
      return { kind: "submit", model: ctx.model, action: intent.first_frame ? "image_to_video" : "text_to_video", requestBody: intent };
    },
    // The upstream snapshot carries a short-lived vendor URL; clients download
    // through GET /v1/videos/{id}/content instead, so only the OpenAI video
    // object is returned.
    render: function (ctx, task) {
      const output = {
        id: task.task_id,
        object: "video",
        model: (task.properties || {}).origin_model_name || "",
        status: statusName(task),
        progress: Number(String(task.progress || "0").replace("%", "")) || 0,
        created_at: Number(task.created_at || 0),
      };
      const data = task.data && typeof task.data === "object" && !Array.isArray(task.data) ? task.data : {};
      if (data.seconds !== undefined) output.seconds = String(data.seconds);
      const completedAt = Number(task.finished_at || 0);
      if (completedAt > 0) output.completed_at = completedAt;
      if (task.status === "FAILURE") output.error = { code: "video_generation_failed", message: task.fail_reason || "The video generation task failed." };
      return output;
    },
  },
};
