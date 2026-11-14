// Defines the page's components and opens the SSE connection they listen on.
import "./components/loam-app.ts";
import { stream } from "./sse.ts";
import { conn } from "./store.ts";

stream.onLive = (live) => conn.setLive(live);
// the components register their listeners when they connect, which happens
// as soon as the elements are defined
stream.connect();
