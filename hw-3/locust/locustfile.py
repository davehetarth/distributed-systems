import random
from locust import FastHttpUser, task, between


class AlbumUser(FastHttpUser):
    wait_time = between(0.1, 0.5)

    @task(3)
    def get_albums(self):
        self.client.get("/albums")

    @task(1)
    def post_album(self):
        album_id = str(random.randint(1000, 9999))
        self.client.post(
            "/albums",
            json={
                "id": album_id,
                "title": f"Album {album_id}",
                "artist": "Load Test",
                "price": 9.99,
            },
            name="/albums [POST]",
        )