FROM python:3.14-slim
ARG APP_COMMIT=
ENV APP_COMMIT=$APP_COMMIT
ENV PYTHONUNBUFFERED=1 PYTHONDONTWRITEBYTECODE=1 DATABASE=/data/tasks.db
WORKDIR /app
COPY requirements.txt ./
RUN pip install --no-cache-dir --disable-pip-version-check -r requirements.txt \
    && mkdir -p /data && chown 10001:10001 /data
COPY bot.py drive.py server.py tglogin.py tgrules.py vault.py admin_auth.py entrypoint.py healthcheck.py ./
COPY static/ ./static/
USER 10001:10001
RUN python -c "import server"
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 CMD ["python", "healthcheck.py"]
ENTRYPOINT ["python", "entrypoint.py"]
CMD ["python", "-m", "uvicorn", "server:app", "--host", "0.0.0.0", "--port", "8080", "--no-access-log", "--no-proxy-headers"]
