// POST /signal — mints a 5-minute, room-scoped AltEngine Channel WS token so two
// AltDrive peers can exchange STUN endpoints and punch through NATs directly P2P.
// No file data or API keys ever pass through this function.
const ROOM_RE = /^[A-Za-z0-9_.:-]{8,96}$/;

export default {
  async fetch(request, env) {
    if (request.method === "GET") {
      return Response.json({
        ok: true,
        service: "altdrive-signal",
        usage: 'POST {"room":"ad_<id>"} to mint a 5-minute room-scoped WebSocket token',
      });
    }
    if (request.method !== "POST") {
      return Response.json({ error: "method not allowed" }, { status: 405 });
    }
    let body;
    try {
      body = await request.json();
    } catch {
      return Response.json({ error: "invalid JSON body" }, { status: 400 });
    }
    const rawRoom = typeof body?.room === "string" ? body.room.trim() : "";
    if (!ROOM_RE.test(rawRoom)) {
      return Response.json(
        { error: "room must be 8-96 characters of [A-Za-z0-9_.:-]" },
        { status: 400 }
      );
    }
    const channel = rawRoom.startsWith("sig:") ? rawRoom : `sig:${rawRoom}`;
    const minted = await env.channel.token(
      { instance: env.SIGNAL_CHANNEL },
      { channels: [channel], publish: "ws", ttlSeconds: 300 }
    );
    return Response.json({
      channel,
      expires_at: minted.expires_at,
      ws_endpoint: minted.ws_endpoint,
      protocols: minted.protocols,
      ws_url: minted.ws_url,
    });
  },
};
