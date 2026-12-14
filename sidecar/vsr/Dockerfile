FROM pytorch/pytorch:2.4.1-cuda12.4-cudnn9-runtime

WORKDIR /app

RUN apt-get update && apt-get install -y --no-install-recommends \
    ffmpeg git libgl1 libegl1 libxkbcommon0 libdbus-1-3 libglib2.0-0 libgomp1 \
    && rm -rf /var/lib/apt/lists/*

# Clone YaoFANGUK/video-subtitle-remover (Apache 2.0) + STTN (MIT)
RUN git clone --depth 1 https://github.com/YaoFANGUK/video-subtitle-remover.git /opt/vsr

COPY requirements.txt .
RUN pip install --no-cache-dir -r requirements.txt && \
    pip install --no-cache-dir -r /opt/vsr/requirements.txt || true

RUN sed -i "s/frame_info\['len'\]/frame_info[\"len\"]/g" /opt/vsr/backend/inpaint/sttn_auto_inpaint.py

COPY app.py .

ENV VSR_DIR=/opt/vsr \
    VSR_PORT=8090 \
    VSR_CACHE_DIR=/tmp/vsr-cache

EXPOSE 8090

CMD ["uvicorn", "app:app", "--host", "0.0.0.0", "--port", "8090"]
