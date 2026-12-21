# Rukibooru

A frontend the main Rukibooru website.

Inspired by the full stack engine "szurubooru", this serves as a frontend for an image gallery archive.
## Features

- Tag suggestions
- Tag categories
- Image rating
- Image source
- Search system
- Fit to screen
- JSON API for posts
## Screenshots

<img width="1902" height="942" alt="Screenshot-2" src="https://github.com/user-attachments/assets/bed26ea8-6966-4053-8dd2-321c2242339a" />
<img width="1903" height="942" alt="Screenshot-1" src="https://github.com/user-attachments/assets/a56b9015-7949-4c9d-8509-4607a2f96d7c" />


## Dependencies

- PostgreSQL, with the gallery tables created and filled
- A media Directory, and optionally a thumbnail directory.
- Docker Compose
- Go 1.26

## Installation

- Copy .env.example to .env, then set DATABASE_URL and the media paths.
- Start it with Docker Compose, or with go run ./cmd/server.
- Open the port in .env, The default bind is 127.0.0.1.
