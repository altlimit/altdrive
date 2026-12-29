import { defineConfig } from "vite";
import vue from "@vitejs/plugin-vue";
import { resolve } from "node:path";

export default defineConfig({
  plugins: [vue()],
  build: {
    // Outputs directly into internal/ui/dist so Wails v3 embeds it in the single binary.
    outDir: resolve(__dirname, "../internal/ui/dist"),
    emptyOutDir: true,
  },
});
