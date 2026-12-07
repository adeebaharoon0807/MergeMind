import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

export default defineConfig({
  plugins: [react()],
  server: {
    host: "localhost",
    port: 5173,
    strictPort: true,
    proxy: {
      "/api/v1": "http://127.0.0.1:9090",
      "/auth": "http://127.0.0.1:9090",
    },
  },
});
