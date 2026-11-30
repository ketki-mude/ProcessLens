FROM python:3.12-slim

WORKDIR /app
ENV PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1

COPY requirements.txt .
RUN pip install --no-cache-dir -r requirements.txt

COPY processlens_worker ./processlens_worker

# Run as an unprivileged user.
RUN useradd --system --no-create-home worker
USER worker

CMD ["python", "-m", "processlens_worker"]
