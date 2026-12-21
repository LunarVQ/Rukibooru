# Rukibooru
___
A frontend the main Rukibooru website.

Inspired by the full stack engine "szurubooru", this serves as a frontend for an image gallery archive.
## Features
___
- Tag suggestions
- Tag categories
- Image rating
- Image source
- Search system
- Fit to screen
- JSON API for posts
## Screenshots
___


## Dependencies
___
- PostgreSQL, with the gallery tables created and filled
- A media Directory, and optionally a thumbnail directory.
- Docker Compose
- Go 1.26

## Installation
___
- Copy .env.example to .env, then set DATABASE_URL and the media paths.
- Start it with Docker Compose, or with go run ./cmd/server.
- Open the port in .env, The default bind is 127.0.0.1.