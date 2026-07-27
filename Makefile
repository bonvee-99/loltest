COMPOSE := docker compose

# Enable profiled services (the harness) for down/clean so they get removed too.
ALL_PROFILES := --profile harness

.PHONY: help up basic load down clean logs ps

help: ## Show this help
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | \
		awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-8s\033[0m %s\n", $$1, $$2}'

up: ## Start services + DBs only (no harness)
	$(COMPOSE) up -d --build

basic: ## Run the basic controlled test (20 users, same rank, 2 games)
	$(COMPOSE) --env-file env/basic.env --profile harness up --build

load: ## Run the customizable load test (env/load.env)
	$(COMPOSE) --env-file env/load.env --profile harness up --build

down: ## Stop and remove containers, keep DB volumes
	$(COMPOSE) $(ALL_PROFILES) down

clean: ## Wipe everything - containers AND volumes (fresh DBs next start)
	$(COMPOSE) $(ALL_PROFILES) down -v --remove-orphans

logs: ## Follow logs from all running services
	$(COMPOSE) logs -f

ps: ## Show container status
	$(COMPOSE) $(ALL_PROFILES) ps
