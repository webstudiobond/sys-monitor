.PHONY: biome biome-fix biome-migrate

biome:
	biome ci .

biome-fix:
	biome check --write .

biome-migrate:
	biome migrate --write
