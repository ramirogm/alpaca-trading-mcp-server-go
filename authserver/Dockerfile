FROM node:22-bookworm-slim
WORKDIR /app
COPY package.json package-lock.json ./
RUN npm ci && npm cache clean --force
COPY tsconfig.json ./
COPY src ./src
# The database and the generated BETTER_AUTH_SECRET live in the volume.
ENV HOST=0.0.0.0 PORT=3000 AUTH_DB=/app/data/auth.db AUTH_ENV_FILE=/app/data/.env NODE_ENV=production
RUN mkdir -p /app/data && chown node:node /app/data
VOLUME /app/data
EXPOSE 3000
USER node
CMD ["sh", "-c", "npx tsx src/migrate.ts && exec npx tsx src/server.ts"]
